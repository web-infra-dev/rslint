package ecmascript

import (
	"math"
	"testing"
)

func TestDateParse(t *testing.T) {
	tests := []struct {
		text    string
		want    float64
		wantOK  bool
		wantNaN bool
	}{
		// Digit-free strings are always NaN.
		{text: "", wantOK: true, wantNaN: true},
		{text: "   ", wantOK: true, wantNaN: true},
		{text: "bad", wantOK: true, wantNaN: true},
		{text: "undefined", wantOK: true, wantNaN: true},
		{text: "null", wantOK: true, wantNaN: true},
		{text: "NaN", wantOK: true, wantNaN: true},
		{text: "GMT", wantOK: true, wantNaN: true},
		// Valid UTC ISO-8601 strings.
		{text: "1970-01-01T00:00:00Z", want: 0, wantOK: true},
		{text: "1969-12-31T23:59:59.999Z", want: -1, wantOK: true},
		{text: "2020", want: 1577836800000, wantOK: true},
		{text: "2020-01", want: 1577836800000, wantOK: true},
		{text: "2020-01-01", want: 1577836800000, wantOK: true},
		{text: "2020-01-01T00:00:00Z", want: 1577836800000, wantOK: true},
		{text: "2020-01-01T00:00:00.1Z", want: 1577836800100, wantOK: true},
		{text: "2020-01-01T00:00:00.12Z", want: 1577836800120, wantOK: true},
		{text: "2020-01-01T00:00:00.1239Z", want: 1577836800123, wantOK: true},
		{text: "2020-01-01T02:00:00+02:00", want: 1577836800000, wantOK: true},
		{text: "2020-01-01T00:00:00-05:30", want: 1577856600000, wantOK: true},
		{text: "2020-01-01T24:00:00Z", want: 1577923200000, wantOK: true},
		{text: "2024-01-01T24:00:00.0000Z", want: 1704153600000, wantOK: true},
		{text: "2024-01-01T24:00:00.0000+02:00", want: 1704146400000, wantOK: true},
		{text: "+275760-09-13T00:00:00.0001Z", want: 8640000000000000, wantOK: true},
		// Valid ECMAScript Date.prototype.toUTCString() strings.
		{text: "Thu, 01 Jan 1970 00:00:00 GMT", want: 0, wantOK: true},
		{text: "Thu, 01 Jan 1970 00:00:00 UTC", want: 0, wantOK: true},
		{text: "Wed, 31 Dec 1969 23:59:59 GMT", want: -1000, wantOK: true},
		{text: "Thu, 29 Feb 2024 23:59:59 GMT", want: 1709251199000, wantOK: true},
		{text: "Mon, 01 Jan 0100 00:00:00 GMT", want: -59011459200000, wantOK: true},
		{text: "Sat, 01 Jan 10000 00:00:00 GMT", want: 253402300800000, wantOK: true},
		{text: "Sat, 13 Sep 275760 00:00:00 GMT", want: 8640000000000000, wantOK: true},
		{text: "Sat, 13 Sep 275760 00:00:01 GMT", wantOK: true, wantNaN: true},
		{text: "0000-01-01", want: -62167219200000, wantOK: true},
		{text: "-000001-01-01", want: -62198755200000, wantOK: true},
		{text: "+275760-09-13T00:00:00.000Z", want: 8640000000000000, wantOK: true},
		{text: "-271821-04-20T00:00:00.000Z", want: -8640000000000000, wantOK: true},
		// Out-of-range ISO-8601 fields and TimeClip overflow are always NaN.
		{text: "2020-00-01", wantOK: true, wantNaN: true},
		{text: "2020-13-01", wantOK: true, wantNaN: true},
		{text: "2020-01-00", wantOK: true, wantNaN: true},
		{text: "2020-01-32", wantOK: true, wantNaN: true},
		{text: "2020-01-01T25:00:00Z", wantOK: true, wantNaN: true},
		{text: "2020-01-01T24:01:00Z", wantOK: true, wantNaN: true},
		{text: "2024-01-01T24:00:00.0001Z", wantOK: true, wantNaN: true},
		{text: "2024-01-01T24:00:00.0000000001Z", wantOK: true, wantNaN: true},
		{text: "2024-01-01T24:00:00.0001+02:00", wantOK: true, wantNaN: true},
		{text: "2024-01-01T24:00:00.0001", wantOK: true, wantNaN: true},
		{text: "2020-01-01T00:60:00Z", wantOK: true, wantNaN: true},
		{text: "2020-01-01T00:00:60Z", wantOK: true, wantNaN: true},
		{text: "2020-01-01T00:00:00+24:00", wantOK: true, wantNaN: true},
		{text: "2020-01-01T00:00:00+00:60", wantOK: true, wantNaN: true},
		{text: "+275760-09-13T00:00:00.001Z", wantOK: true, wantNaN: true},
		{text: "-271821-04-19T23:59:59.999Z", wantOK: true, wantNaN: true},
		{text: "+999999-01-01", wantOK: true, wantNaN: true},
		// Local-timezone, calendar-rollover, and non-ISO strings remain unknown.
		{text: "2020-01-01T00:00:00", wantOK: false},
		{text: "2020-02-30", wantOK: false},
		{text: "2019-02-29", wantOK: false},
		{text: "-000000-01-01", wantOK: false},
		{text: "Jan 1, 2020", wantOK: false},
		{text: "0000-00-00 00:00:00", wantOK: false},
		{text: "Sat, 01 Jan 0000 00:00:00 GMT", wantOK: false},
		{text: "Fri, 01 Jan -0001 00:00:00 GMT", wantOK: false},
		{text: "Thu, 30 Feb 2020 00:00:00 GMT", wantOK: false},
		{text: "1", wantOK: false},
	}

	for _, test := range tests {
		got, ok := DateParse(test.text)
		if ok != test.wantOK {
			t.Errorf("DateParse(%q) ok = %v, want %v (got=%v)", test.text, ok, test.wantOK, got)
			continue
		}
		if !ok {
			continue
		}
		if test.wantNaN {
			if !math.IsNaN(got) {
				t.Errorf("DateParse(%q) = %v, want NaN", test.text, got)
			}
		} else if math.Float64bits(got) != math.Float64bits(test.want) {
			t.Errorf("DateParse(%q) = %v, want %v", test.text, got, test.want)
		}
	}
}

func TestDateParseMayBeNaN(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"", true},
		{"bad", true},
		{"0000-00-00 00:00:00", true},
		{"2024-01-01T24:00:00.0001Z", true},
		{"2024-01-01T24:00:00.0001", true},
		{"+275760-09-13T00:00:00.001Z", true},
		{"+275760-09-13T00:00:00", true},
		{"2024-01-01", false},
		{"2024-01-01T00:00:00Z", false},
		{"2024-01-01T00:00:00", false},
		{"2024-01-01T24:00:00.0000Z", false},
		{"Thu, 01 Jan 1970 00:00:00 GMT", false},
		{"Sat, 13 Sep 275760 00:00:01 GMT", true},
	} {
		if got := DateParseMayBeNaN(tc.text); got != tc.want {
			t.Errorf("DateParseMayBeNaN(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}
