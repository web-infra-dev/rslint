package ecmascript

import "math"

const (
	msPerDay    = 86_400_000
	maxTimeClip = 8_640_000_000_000_000
)

// DateParse evaluates the platform- and timezone-independent subset of
// ECMAScript Date.parse (§21.4.3.2):
//   - Strings with no ASCII digits always produce NaN.
//   - Valid UTC ISO-8601 Date Time Strings (§21.4.1.15) and ECMAScript
//     Date.prototype.toUTCString() strings return their exact epoch millisecond
//     timestamp (or NaN when out of TimeClip range or when ISO-8601 fields are
//     strictly out of range).
//   - Non-ISO strings with digits, local-timezone ISO date-times, and invalid
//     calendar dates whose rollover is engine-dependent return (0, false).
func DateParse(text string) (float64, bool) {
	value, known, _ := parseDateText(text)
	return value, known
}

// DateParseMayBeNaN reports whether Date.parse(text) produces NaN or falls into
// ECMAScript's implementation-defined non-ISO parser where NaN cannot be ruled out.
func DateParseMayBeNaN(text string) bool {
	value, known, definiteFinite := parseDateText(text)
	if known {
		return math.IsNaN(value)
	}
	return !definiteFinite
}

func parseDateText(text string) (value float64, known bool, definiteFinite bool) {
	hasDigit := false
	for i := range len(text) {
		if text[i] >= '0' && text[i] <= '9' {
			hasDigit = true
			break
		}
	}
	if !hasDigit {
		return math.NaN(), true, false
	}

	if value, ok := parseUTCDateString(text); ok {
		return value, true, !math.IsNaN(value)
	}

	pos := 0
	var year int64
	if text[0] == '+' || text[0] == '-' {
		if len(text) < 7 {
			return 0, false, false
		}
		y, ok := parseASCIIDigits(text[1:7])
		if !ok {
			return 0, false, false
		}
		if text[0] == '-' {
			if y == 0 {
				// `-000000` is rejected by ISO-8601 and falls back to engine-specific parsing.
				return 0, false, false
			}
			year = -y
		} else {
			year = y
		}
		pos = 7
	} else {
		if len(text) < 4 {
			return 0, false, false
		}
		y, ok := parseASCIIDigits(text[0:4])
		if !ok {
			return 0, false, false
		}
		year = y
		pos = 4
	}

	month := int64(1)
	day := int64(1)
	if pos < len(text) && text[pos] == '-' {
		if pos+3 > len(text) {
			return 0, false, false
		}
		m, ok := parseASCIIDigits(text[pos+1 : pos+3])
		if !ok {
			return 0, false, false
		}
		month = m
		pos += 3
		if pos < len(text) && text[pos] == '-' {
			if pos+3 > len(text) {
				return 0, false, false
			}
			d, ok := parseASCIIDigits(text[pos+1 : pos+3])
			if !ok {
				return 0, false, false
			}
			day = d
			pos += 3
		}
	}

	var hour, minute, second, millis, tzOffsetMs int64
	hasNonZeroFrac := false
	hasTime := false
	hasTZ := false
	if pos < len(text) {
		if text[pos] != 'T' {
			return 0, false, false
		}
		hasTime = true
		pos++
		if pos+5 > len(text) || text[pos+2] != ':' {
			return 0, false, false
		}
		h, okH := parseASCIIDigits(text[pos : pos+2])
		m, okM := parseASCIIDigits(text[pos+3 : pos+5])
		if !okH || !okM {
			return 0, false, false
		}
		hour, minute = h, m
		pos += 5
		if pos < len(text) && text[pos] == ':' {
			if pos+3 > len(text) {
				return 0, false, false
			}
			s, okS := parseASCIIDigits(text[pos+1 : pos+3])
			if !okS {
				return 0, false, false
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
					return 0, false, false
				}
				scale := int64(100)
				for i := fracStart; i < pos; i++ {
					digit := text[i] - '0'
					if digit != 0 {
						hasNonZeroFrac = true
					}
					if scale > 0 {
						millis += int64(digit) * scale
						scale /= 10
					}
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
					return 0, false, false
				}
				tzH, okH := parseASCIIDigits(text[pos+1 : pos+3])
				tzM, okM := parseASCIIDigits(text[pos+4 : pos+6])
				if !okH || !okM {
					return 0, false, false
				}
				if tzH > 23 || tzM > 59 {
					return math.NaN(), true, false
				}
				tzOffsetMs = (tzH*60 + tzM) * 60_000
				if text[pos] == '-' {
					tzOffsetMs = -tzOffsetMs
				}
				hasTZ = true
				pos += 6
			default:
				return 0, false, false
			}
		}
	}

	if pos != len(text) {
		return 0, false, false
	}

	if month < 1 || month > 12 || day < 1 || day > 31 ||
		hour > 24 || (hour == 24 && (minute != 0 || second != 0 || hasNonZeroFrac)) ||
		minute > 59 || second > 59 {
		return math.NaN(), true, false
	}
	if day > daysInMonth(year, month) {
		// Calendar rollover (e.g. Feb 30) differs from strict ISO validation in V8.
		return 0, false, false
	}
	if hasTime && !hasTZ {
		// ISO date-time without a timezone uses the host local timezone, but is
		// guaranteed finite away from the TimeClip boundary years.
		return 0, false, year > -271821 && year < 275760
	}

	days := daysFromCivil(year, month, day)
	totalMs := days*msPerDay + hour*3_600_000 + minute*60_000 + second*1000 + millis - tzOffsetMs
	if totalMs < -maxTimeClip || totalMs > maxTimeClip {
		return math.NaN(), true, false
	}
	return float64(totalMs), true, true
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

// parseUTCDateString parses ECMAScript Date.prototype.toUTCString() output
// (`DayName, DD MonthName YYYY HH:mm:ss GMT` or `UTC`) for unambiguous years
// 100..275760 with valid calendar dates.
func parseUTCDateString(text string) (float64, bool) {
	// Minimum length: "Thu, 01 Jan 0100 00:00:00 GMT" (29 bytes).
	if len(text) < 29 || text[3] != ',' || text[4] != ' ' || text[7] != ' ' || text[11] != ' ' {
		return 0, false
	}
	switch text[0:3] {
	case "Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat":
	default:
		return 0, false
	}
	day, ok := parseASCIIDigits(text[5:7])
	if !ok {
		return 0, false
	}
	var month int64
	switch text[8:11] {
	case "Jan":
		month = 1
	case "Feb":
		month = 2
	case "Mar":
		month = 3
	case "Apr":
		month = 4
	case "May":
		month = 5
	case "Jun":
		month = 6
	case "Jul":
		month = 7
	case "Aug":
		month = 8
	case "Sep":
		month = 9
	case "Oct":
		month = 10
	case "Nov":
		month = 11
	case "Dec":
		month = 12
	default:
		return 0, false
	}
	// Remainder must end with " HH:mm:ss GMT" or " HH:mm:ss UTC" (13 bytes).
	yearEnd := len(text) - 13
	yearLen := yearEnd - 12
	if yearLen < 4 || yearLen > 6 || text[yearEnd] != ' ' {
		return 0, false
	}
	year, ok := parseASCIIDigits(text[12:yearEnd])
	// Years 0000..0099 undergo century adjustment in V8's non-ISO parser.
	if !ok || year < 100 {
		return 0, false
	}
	timePart := text[yearEnd+1:]
	if len(timePart) != 12 || timePart[2] != ':' || timePart[5] != ':' || timePart[8] != ' ' {
		return 0, false
	}
	tz := timePart[9:]
	if tz != "GMT" && tz != "UTC" {
		return 0, false
	}
	hour, okH := parseASCIIDigits(timePart[0:2])
	minute, okM := parseASCIIDigits(timePart[3:5])
	second, okS := parseASCIIDigits(timePart[6:8])
	if !okH || !okM || !okS || hour > 23 || minute > 59 || second > 59 {
		return 0, false
	}
	if day < 1 || day > daysInMonth(year, month) {
		return 0, false
	}
	days := daysFromCivil(year, month, day)
	totalMs := days*msPerDay + hour*3_600_000 + minute*60_000 + second*1000
	if totalMs < -maxTimeClip || totalMs > maxTimeClip {
		return math.NaN(), true
	}
	return float64(totalMs), true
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
