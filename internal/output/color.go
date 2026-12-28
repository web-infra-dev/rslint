package output

import (
	"bufio"
	"strings"

	"github.com/fatih/color"
)

type colorSpan struct {
	prefix string
	suffix string
}

func (s colorSpan) wrap(value string) string {
	if s.prefix == "" && s.suffix == "" {
		return value
	}
	return s.prefix + value + s.suffix
}

func (s colorSpan) writeString(w *bufio.Writer, value string) {
	if s.prefix != "" {
		_, _ = w.WriteString(s.prefix)
	}
	_, _ = w.WriteString(value)
	if s.suffix != "" {
		_, _ = w.WriteString(s.suffix)
	}
}

func (s colorSpan) writeBytes(w *bufio.Writer, value []byte) {
	if s.prefix != "" {
		_, _ = w.WriteString(s.prefix)
	}
	_, _ = w.Write(value)
	if s.suffix != "" {
		_, _ = w.WriteString(s.suffix)
	}
}

type colorScheme struct {
	ruleName    colorSpan
	fileName    colorSpan
	startText   colorSpan
	errorText   colorSpan
	successText colorSpan
	dimText     colorSpan
	borderText  colorSpan
	warnText    colorSpan
}

func newPinnedColorSpan(attrs ...color.Attribute) colorSpan {
	const sentinel = "\x00"
	c := color.New(attrs...)
	c.EnableColor()
	prefix, suffix, ok := strings.Cut(c.Sprint(sentinel), sentinel)
	if !ok {
		return colorSpan{}
	}
	return colorSpan{prefix: prefix, suffix: suffix}
}

var (
	enabledColorScheme = colorScheme{
		ruleName:    newPinnedColorSpan(color.FgHiGreen),
		fileName:    newPinnedColorSpan(color.FgCyan, color.Italic),
		startText:   newPinnedColorSpan(color.FgCyan, color.Bold),
		errorText:   newPinnedColorSpan(color.FgRed, color.Bold),
		successText: newPinnedColorSpan(color.FgGreen, color.Bold),
		dimText:     newPinnedColorSpan(color.Faint),
		borderText:  newPinnedColorSpan(color.Faint),
		warnText:    newPinnedColorSpan(color.FgYellow),
	}
	disabledColorScheme = colorScheme{}
)

func newColorScheme(enabled bool) colorScheme {
	if enabled {
		return enabledColorScheme
	}
	return disabledColorScheme
}
