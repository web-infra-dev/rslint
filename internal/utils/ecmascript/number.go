package ecmascript

import (
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/jsnum"
)

// NumberToUint32 applies ECMAScript's modulo-2^32 integer conversion.
func NumberToUint32(number float64) uint32 {
	if math.IsNaN(number) || math.IsInf(number, 0) || number == 0 {
		return 0
	}
	remainder := math.Mod(math.Trunc(number), 1<<32)
	if remainder < 0 {
		remainder += 1 << 32
	}
	return uint32(remainder)
}

// NumberToString uses the same ECMAScript conversion as tsgo's scanner.
func NumberToString(value float64) string {
	return jsnum.Number(value).String()
}

// StringToNumber applies JavaScript's StringToNumber operation. The boolean is
// false exactly when JavaScript would produce NaN; infinities and signed zero
// are valid results.
func StringToNumber(value string) (float64, bool) {
	value = StringTrim(value)
	if value == "" {
		return 0, true
	}

	switch value {
	case "Infinity", "+Infinity":
		return math.Inf(1), true
	case "-Infinity":
		return math.Inf(-1), true
	}

	if strings.ContainsRune(value, '_') {
		return 0, false
	}

	prefixStart := 0
	if value[0] == '+' || value[0] == '-' {
		prefixStart = 1
	}
	if len(value) > prefixStart+2 && value[prefixStart] == '0' {
		base := 0
		switch value[prefixStart+1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			// StringToNumber accepts only unsigned non-decimal prefixes.
			if prefixStart != 0 {
				return 0, false
			}
			digits := value[2:]
			if digits[0] == '+' || digits[0] == '-' {
				return 0, false
			}
			if u, err := strconv.ParseUint(digits, base, 64); err == nil {
				return float64(u), true
			} else if !errors.Is(err, strconv.ErrRange) {
				return 0, false
			}
			integer, ok := new(big.Int).SetString(digits, base)
			if !ok {
				return 0, false
			}
			number, _ := new(big.Float).SetInt(integer).Float64()
			return number, true
		}
	}

	number, err := strconv.ParseFloat(value, 64)
	if math.IsNaN(number) {
		return 0, false
	}
	if err != nil {
		// Decimal overflow and underflow are valid infinities and zeroes.
		// Other parse failures are NaN.
		if errors.Is(err, strconv.ErrRange) {
			return number, true
		}
		return 0, false
	}
	// ParseFloat additionally accepts Go's Inf spellings; JavaScript does not.
	if math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

// NumberParseInt parses the longest integer prefix using JavaScript's parseInt
// radix, whitespace, and sign rules. The radix has already undergone ToInt32.
func NumberParseInt(text string, radix int32) float64 {
	if radix != 0 && (radix < 2 || radix > 36) {
		return math.NaN()
	}
	text = strings.TrimLeftFunc(text, IsWhiteSpaceOrLineTerminator)
	sign := 1.0
	if len(text) > 0 && (text[0] == '+' || text[0] == '-') {
		if text[0] == '-' {
			sign = -1
		}
		text = text[1:]
	}
	if radix == 0 || radix == 16 {
		if len(text) >= 2 && text[0] == '0' && (text[1] == 'x' || text[1] == 'X') {
			text = text[2:]
			radix = 16
		}
	}
	if radix == 0 {
		radix = 10
	}
	end := 0
	for end < len(text) {
		var digit int32
		switch ch := text[end]; {
		case ch >= '0' && ch <= '9':
			digit = int32(ch - '0')
		case ch >= 'a' && ch <= 'z':
			digit = int32(ch-'a') + 10
		case ch >= 'A' && ch <= 'Z':
			digit = int32(ch-'A') + 10
		default:
			digit = 36
		}
		if digit >= radix {
			break
		}
		end++
	}
	if end == 0 {
		return math.NaN()
	}
	if u, err := strconv.ParseUint(text[:end], int(radix), 64); err == nil {
		return math.Copysign(float64(u), sign)
	}
	integer, ok := new(big.Int).SetString(text[:end], int(radix))
	if !ok {
		return math.NaN()
	}
	number, _ := new(big.Float).SetInt(integer).Float64()
	return math.Copysign(number, sign)
}

// NumberParseFloat parses the longest StrDecimalLiteral prefix using
// JavaScript's parseFloat / Number.parseFloat whitespace, sign, Infinity,
// decimal, and exponent rules.
func NumberParseFloat(text string) float64 {
	text = strings.TrimLeftFunc(text, IsWhiteSpaceOrLineTerminator)
	sign := 1.0
	if len(text) > 0 && (text[0] == '+' || text[0] == '-') {
		if text[0] == '-' {
			sign = -1
		}
		text = text[1:]
	}
	if strings.HasPrefix(text, "Infinity") {
		return math.Copysign(math.Inf(1), sign)
	}
	end := 0
	for end < len(text) && text[end] >= '0' && text[end] <= '9' {
		end++
	}
	hasDigits := end > 0
	if end < len(text) && text[end] == '.' {
		fracStart := end + 1
		end = fracStart
		for end < len(text) && text[end] >= '0' && text[end] <= '9' {
			end++
		}
		hasDigits = hasDigits || end > fracStart
	}
	if !hasDigits {
		return math.NaN()
	}
	if end < len(text) && (text[end] == 'e' || text[end] == 'E') {
		expPos := end + 1
		if expPos < len(text) && (text[expPos] == '+' || text[expPos] == '-') {
			expPos++
		}
		expDigitsStart := expPos
		for expPos < len(text) && text[expPos] >= '0' && text[expPos] <= '9' {
			expPos++
		}
		if expPos > expDigitsStart {
			end = expPos
		}
	}
	number, err := strconv.ParseFloat(text[:end], 64)
	if math.IsNaN(number) || (err != nil && !errors.Is(err, strconv.ErrRange)) {
		return math.NaN()
	}
	return math.Copysign(number, sign)
}

// StringToBigInt applies JavaScript's StringToBigInt operation. Decimal
// strings, including those with leading zeroes, are decimal; only unsigned
// 0x, 0o, and 0b prefixes select another radix. The boolean is false exactly
// when JavaScript would produce a syntax error while converting the string.
func StringToBigInt(value string) (*big.Int, bool) {
	value = StringTrim(value)
	if value == "" {
		return new(big.Int), true
	}

	sign := 1
	hasSign := false
	if value[0] == '+' || value[0] == '-' {
		hasSign = true
		if value[0] == '-' {
			sign = -1
		}
		value = value[1:]
		if value == "" {
			return nil, false
		}
	}

	base := 10
	digits := value
	if len(value) >= 2 && value[0] == '0' {
		switch value[1] {
		case 'x', 'X':
			if hasSign {
				return nil, false
			}
			base, digits = 16, value[2:]
		case 'o', 'O':
			if hasSign {
				return nil, false
			}
			base, digits = 8, value[2:]
		case 'b', 'B':
			if hasSign {
				return nil, false
			}
			base, digits = 2, value[2:]
		}
	}
	if digits == "" || digits[0] == '+' || digits[0] == '-' {
		return nil, false
	}

	n, ok := new(big.Int).SetString(digits, base)
	if !ok {
		return nil, false
	}
	if sign < 0 {
		n.Neg(n)
	}
	return n, true
}
