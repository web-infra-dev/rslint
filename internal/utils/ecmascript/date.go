package ecmascript

import "math"

const (
	msPerDay    = 86_400_000
	maxTimeClip = 8_640_000_000_000_000
)

// DateParse evaluates the platform- and timezone-independent subset of
// ECMAScript Date.parse (§21.4.3.2):
//   - Strings with no ASCII digits always produce NaN.
//   - Valid UTC ISO-8601 Date Time Strings (§21.4.1.15) return their exact
//     epoch millisecond timestamp (or NaN when out of TimeClip range or when
//     ISO-8601 fields are strictly out of range).
//   - Non-ISO strings with digits, local-timezone ISO date-times, and invalid
//     calendar dates whose rollover is engine-dependent return (0, false).
func DateParse(text string) (float64, bool) {
	hasDigit := false
	for i := range len(text) {
		if text[i] >= '0' && text[i] <= '9' {
			hasDigit = true
			break
		}
	}
	if !hasDigit {
		return math.NaN(), true
	}

	pos := 0
	var year int64
	if text[0] == '+' || text[0] == '-' {
		if len(text) < 7 {
			return 0, false
		}
		y, ok := parseASCIIDigits(text[1:7])
		if !ok {
			return 0, false
		}
		if text[0] == '-' {
			if y == 0 {
				// `-000000` is rejected by ISO-8601 and falls back to engine-specific parsing.
				return 0, false
			}
			year = -y
		} else {
			year = y
		}
		pos = 7
	} else {
		if len(text) < 4 {
			return 0, false
		}
		y, ok := parseASCIIDigits(text[0:4])
		if !ok {
			return 0, false
		}
		year = y
		pos = 4
	}

	month := int64(1)
	day := int64(1)
	if pos < len(text) && text[pos] == '-' {
		if pos+3 > len(text) {
			return 0, false
		}
		m, ok := parseASCIIDigits(text[pos+1 : pos+3])
		if !ok {
			return 0, false
		}
		month = m
		pos += 3
		if pos < len(text) && text[pos] == '-' {
			if pos+3 > len(text) {
				return 0, false
			}
			d, ok := parseASCIIDigits(text[pos+1 : pos+3])
			if !ok {
				return 0, false
			}
			day = d
			pos += 3
		}
	}

	var hour, minute, second, millis, tzOffsetMs int64
	hasTime := false
	hasTZ := false
	if pos < len(text) {
		if text[pos] != 'T' {
			return 0, false
		}
		hasTime = true
		pos++
		if pos+5 > len(text) || text[pos+2] != ':' {
			return 0, false
		}
		h, okH := parseASCIIDigits(text[pos : pos+2])
		m, okM := parseASCIIDigits(text[pos+3 : pos+5])
		if !okH || !okM {
			return 0, false
		}
		hour, minute = h, m
		pos += 5
		if pos < len(text) && text[pos] == ':' {
			if pos+3 > len(text) {
				return 0, false
			}
			s, okS := parseASCIIDigits(text[pos+1 : pos+3])
			if !okS {
				return 0, false
			}
			second = s
			pos += 3
			if pos < len(text) && text[pos] == '.' {
				pos++
				fracStart := pos
				for pos < len(text) && text[pos] >= '0' && text[pos] <= '9' {
					pos++
				}
				if pos == fracStart {
					return 0, false
				}
				scale := int64(100)
				for i := fracStart; i < pos && scale > 0; i++ {
					millis += int64(text[i]-'0') * scale
					scale /= 10
				}
			}
		}
		if pos < len(text) {
			switch text[pos] {
			case 'Z':
				hasTZ = true
				pos++
			case '+', '-':
				if pos+6 != len(text) || text[pos+3] != ':' {
					return 0, false
				}
				tzH, okH := parseASCIIDigits(text[pos+1 : pos+3])
				tzM, okM := parseASCIIDigits(text[pos+4 : pos+6])
				if !okH || !okM {
					return 0, false
				}
				if tzH > 23 || tzM > 59 {
					return math.NaN(), true
				}
				tzOffsetMs = (tzH*60 + tzM) * 60_000
				if text[pos] == '-' {
					tzOffsetMs = -tzOffsetMs
				}
				hasTZ = true
				pos += 6
			default:
				return 0, false
			}
		}
	}

	if pos != len(text) {
		return 0, false
	}

	if month < 1 || month > 12 || day < 1 || day > 31 ||
		hour > 24 || (hour == 24 && (minute != 0 || second != 0 || millis != 0)) ||
		minute > 59 || second > 59 {
		return math.NaN(), true
	}
	if day > daysInMonth(year, month) {
		// Calendar rollover (e.g. Feb 30) differs from strict ISO validation in V8.
		return 0, false
	}
	if hasTime && !hasTZ {
		// ISO date-time without a timezone uses the host local timezone.
		return 0, false
	}

	days := daysFromCivil(year, month, day)
	totalMs := days*msPerDay + hour*3_600_000 + minute*60_000 + second*1000 + millis - tzOffsetMs
	if totalMs < -maxTimeClip || totalMs > maxTimeClip {
		return math.NaN(), true
	}
	return float64(totalMs), true
}

func parseASCIIDigits(text string) (int64, bool) {
	if text == "" {
		return 0, false
	}
	var value int64
	for i := range len(text) {
		ch := text[i]
		if ch < '0' || ch > '9' {
			return 0, false
		}
		value = value*10 + int64(ch-'0')
	}
	return value, true
}

func daysInMonth(year, month int64) int64 {
	switch month {
	case 2:
		if (year%4 == 0 && year%100 != 0) || year%400 == 0 {
			return 29
		}
		return 28
	case 4, 6, 9, 11:
		return 30
	default:
		return 31
	}
}

// daysFromCivil converts a proleptic Gregorian date to days since 1970-01-01.
func daysFromCivil(year, month, day int64) int64 {
	if month <= 2 {
		year--
	}
	era := year / 400
	if year < 0 && year%400 != 0 {
		era--
	}
	yoe := year - era*400
	m := month
	if m > 2 {
		m -= 3
	} else {
		m += 9
	}
	doy := (153*m+2)/5 + day - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468
}
