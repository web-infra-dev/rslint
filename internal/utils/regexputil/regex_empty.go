package regexputil

import (
	"strings"

	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

type emptyFrame struct {
	isAssertion      bool
	disjunctionEmpty bool
	altEmpty         bool
}

type captureGroupInfo struct {
	counted  bool
	count    int
	hasNamed bool
}

func (info *captureGroupInfo) ensure(pattern string) {
	if !info.counted {
		info.count, info.hasNamed = esregexp.CapturingGroupCount(pattern)
		info.counted = true
	}
}

// CanMatchEmpty reports whether an ECMAScript regular-expression pattern can
// match a zero-length string under flags.
//
// Invalid patterns fail closed (return true). Zero-width assertions,
// lookarounds, backreferences, and v-flag class string literals (\q{...}) are
// treated conservatively as able to match the empty string.
func CanMatchEmpty(pattern string, flags RegexFlags) bool {
	if !IsValidRegexPattern(pattern, flags) {
		return true
	}
	pattern = ecmascript.CombineSurrogatePairs(pattern)

	var stackBuf [8]emptyFrame
	stack := append(stackBuf[:0], emptyFrame{altEmpty: true})
	var groups captureGroupInfo

	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '|':
			top := &stack[len(stack)-1]
			top.disjunctionEmpty = top.disjunctionEmpty || top.altEmpty
			top.altEmpty = true
			i++

		case '(':
			next, isAssertion, ok := parseGroupOpener(pattern, i)
			if !ok {
				return true
			}
			stack = append(stack, emptyFrame{
				isAssertion: isAssertion,
				altEmpty:    true,
			})
			i = next

		case ')':
			if len(stack) <= 1 {
				return true
			}
			frame := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			atomEmpty := frame.isAssertion || frame.disjunctionEmpty || frame.altEmpty
			i++
			var minZero bool
			i, minZero = consumeQuantifier(pattern, i)
			if minZero {
				atomEmpty = true
			}
			top := &stack[len(stack)-1]
			top.altEmpty = top.altEmpty && atomEmpty

		case '^', '$':
			i++

		case '[':
			end, ok := ClassEnd(pattern, i, flags)
			if !ok {
				return true
			}
			atomEmpty := flags.UnicodeSets && classContainsQString(pattern[i+1:end-1], flags)
			i = end
			var minZero bool
			i, minZero = consumeQuantifier(pattern, i)
			if minZero {
				atomEmpty = true
			}
			top := &stack[len(stack)-1]
			top.altEmpty = top.altEmpty && atomEmpty

		case '\\':
			if i+1 >= len(pattern) {
				return true
			}
			nextChar := pattern[i+1]
			if nextChar == 'b' || nextChar == 'B' {
				i += 2
				continue
			}

			var atomEmpty bool
			escapedAstralLegacy := false
			switch {
			case nextChar == 'k' && i+2 < len(pattern) && pattern[i+2] == '<':
				if !flags.UV() {
					groups.ensure(pattern)
				}
				if flags.UV() || groups.hasNamed {
					_, next, ok := readAngleName(pattern, i+2)
					if !ok {
						return true
					}
					atomEmpty = true
					i = next
				} else {
					i += 2
				}

			case isRegexDigit(nextChar):
				var next int
				next, atomEmpty = consumeDecimalOrOctalEscape(pattern, i, flags, &groups)
				i = next

			case nextChar == 'c':
				if i+2 < len(pattern) && isASCIILetter(pattern[i+2]) {
					i += 3
				} else if flags.UV() {
					return true
				} else {
					// Outside a character class in Annex B, a bare `\c` not
					// followed by an ASCII letter is a literal `\` followed by `c`.
					i++
				}

			case nextChar == 'u' && flags.UV():
				step, ok := SkipPatternEscape(pattern, i, flags)
				if !ok {
					return true
				}
				if high, fixed := regexFixedUnicodeEscape(pattern, i); fixed && high >= 0xD800 && high <= 0xDBFF {
					if low, lowFixed := regexFixedUnicodeEscape(pattern, i+step); lowFixed && low >= 0xDC00 && low <= 0xDFFF {
						step += 6
					}
				}
				i += step

			default:
				step, ok := SkipPatternEscape(pattern, i, flags)
				if !ok {
					return true
				}
				if !flags.UV() && nextChar != 'x' && nextChar != 'u' && nextChar != 'p' && nextChar != 'P' && nextChar != 'q' {
					if r, _ := ecmascript.DecodeStringRune(pattern[i+1:]); r > 0xFFFF {
						// In legacy mode, `\` escapes only the high surrogate; any
						// trailing quantifier applies only to the low surrogate.
						escapedAstralLegacy = true
					}
				}
				i += step
			}

			var minZero bool
			i, minZero = consumeQuantifier(pattern, i)
			if minZero && !escapedAstralLegacy {
				atomEmpty = true
			}
			top := &stack[len(stack)-1]
			top.altEmpty = top.altEmpty && atomEmpty

		default:
			r, w := ecmascript.DecodeStringRune(pattern[i:])
			if w == 0 {
				w = 1
			}
			i += w
			var minZero bool
			i, minZero = consumeQuantifier(pattern, i)
			// Outside u/v mode, a raw astral character is two UTF-16 code-unit
			// atoms: the high surrogate is never quantified, so any trailing
			// quantifier applies only to the low surrogate.
			atomEmpty := minZero && (flags.UV() || r <= 0xFFFF)
			top := &stack[len(stack)-1]
			top.altEmpty = top.altEmpty && atomEmpty
		}
	}

	if len(stack) != 1 {
		return true
	}
	return stack[0].disjunctionEmpty || stack[0].altEmpty
}

func parseGroupOpener(pattern string, start int) (next int, isAssertion bool, ok bool) {
	if start+1 >= len(pattern) {
		return 0, false, false
	}
	if pattern[start+1] != '?' {
		return start + 1, false, true
	}
	if start+2 >= len(pattern) {
		return 0, false, false
	}
	switch pattern[start+2] {
	case ':':
		return start + 3, false, true
	case '=', '!':
		return start + 3, true, true
	case '<':
		if start+3 < len(pattern) && (pattern[start+3] == '=' || pattern[start+3] == '!') {
			return start + 4, true, true
		}
		_, next, ok = readAngleName(pattern, start+2)
		return next, false, ok
	default:
		if isInlineModifierGroup(pattern[start+2:]) {
			colon := strings.IndexByte(pattern[start+2:], ':')
			if colon >= 0 {
				return start + 2 + colon + 1, false, true
			}
		}
		return 0, false, false
	}
}

func consumeDecimalOrOctalEscape(pattern string, i int, flags RegexFlags, groups *captureGroupInfo) (next int, isBackref bool) {
	first := pattern[i+1]
	if first >= '1' && first <= '9' {
		j := i + 1
		value := 0
		overflow := false
		for j < len(pattern) && isRegexDigit(pattern[j]) {
			digit := int(pattern[j] - '0')
			if !overflow {
				if value > (1<<30-digit)/10 {
					overflow = true
				} else {
					value = value*10 + digit
				}
			}
			j++
		}
		if flags.UV() {
			return j, true
		}
		if !overflow {
			groups.ensure(pattern)
			if value <= groups.count {
				return j, true
			}
		}
	}
	if flags.UV() {
		return i + 2, false
	}
	if first == '8' || first == '9' {
		return i + 2, false
	}
	end := i + 2
	if end < len(pattern) && pattern[end] >= '0' && pattern[end] <= '7' {
		end++
		if first <= '3' && end < len(pattern) && pattern[end] >= '0' && pattern[end] <= '7' {
			end++
		}
	}
	return end, false
}

func consumeQuantifier(pattern string, i int) (next int, minZero bool) {
	if i >= len(pattern) {
		return i, false
	}
	switch pattern[i] {
	case '*', '?':
		next = i + 1
		minZero = true
	case '+':
		next = i + 1
	case '{':
		j := i + 1
		if j >= len(pattern) || !isRegexDigit(pattern[j]) {
			return i, false
		}
		allZero := true
		for j < len(pattern) && isRegexDigit(pattern[j]) {
			if pattern[j] != '0' {
				allZero = false
			}
			j++
		}
		if j < len(pattern) && pattern[j] == ',' {
			j++
			for j < len(pattern) && isRegexDigit(pattern[j]) {
				j++
			}
		}
		if j >= len(pattern) || pattern[j] != '}' {
			return i, false
		}
		next = j + 1
		minZero = allZero
	default:
		return i, false
	}
	if next < len(pattern) && pattern[next] == '?' {
		next++
	}
	return next, minZero
}

func classContainsQString(body string, flags RegexFlags) bool {
	if !strings.Contains(body, `\q{`) {
		return false
	}
	for i := 0; i < len(body); {
		if body[i] == '\\' {
			if strings.HasPrefix(body[i:], `\q{`) {
				return true
			}
			step, ok := SkipPatternEscape(body, i, flags)
			if !ok {
				return true
			}
			i += step
			continue
		}
		_, w := ecmascript.DecodeStringRune(body[i:])
		if w == 0 {
			w = 1
		}
		i += w
	}
	return false
}
