package output

import (
	"bufio"
	"strconv"
)

type githubFormatter struct {
	numBuf [24]byte
}

func (*githubFormatter) begin(_ *bufio.Writer, _ Report, _ bool) error { return nil }

func (f *githubFormatter) diagnostic(w *bufio.Writer, diagnostic *Diagnostic, relativePath string) error {
	prefix := "::notice file="
	switch diagnostic.Severity {
	case SeverityError:
		prefix = "::error file="
	case SeverityWarning:
		prefix = "::warning file="
	}

	_, _ = w.WriteString(prefix)
	writeGitHubProperty(w, relativePath)
	_, _ = w.WriteString(",line=")
	_, _ = w.Write(strconv.AppendInt(f.numBuf[:0], int64(diagnostic.Start.Line+1), 10))
	_, _ = w.WriteString(",endLine=")
	_, _ = w.Write(strconv.AppendInt(f.numBuf[:0], int64(diagnostic.End.Line+1), 10))
	_, _ = w.WriteString(",col=")
	_, _ = w.Write(strconv.AppendInt(f.numBuf[:0], int64(diagnostic.Start.Column+1), 10))
	_, _ = w.WriteString(",endColumn=")
	_, _ = w.Write(strconv.AppendInt(f.numBuf[:0], int64(diagnostic.End.Column+1), 10))
	_, _ = w.WriteString(",title=")
	writeGitHubProperty(w, diagnostic.RuleName)
	_, _ = w.WriteString("::")
	writeGitHubData(w, diagnostic.Message)
	_ = w.WriteByte('\n')
	return nil
}

func (*githubFormatter) finish(_ *bufio.Writer, _ Report) error { return nil }

func writeGitHubData(w *bufio.Writer, value string) {
	start := 0
	for i := range len(value) {
		var esc string
		switch value[i] {
		case '%':
			esc = "%25"
		case '\r':
			esc = "%0D"
		case '\n':
			esc = "%0A"
		default:
			continue
		}
		if start < i {
			_, _ = w.WriteString(value[start:i])
		}
		_, _ = w.WriteString(esc)
		start = i + 1
	}
	if start < len(value) {
		_, _ = w.WriteString(value[start:])
	}
}

func writeGitHubProperty(w *bufio.Writer, value string) {
	start := 0
	for i := range len(value) {
		var esc string
		switch value[i] {
		case '%':
			esc = "%25"
		case '\r':
			esc = "%0D"
		case '\n':
			esc = "%0A"
		case ':':
			esc = "%3A"
		case ',':
			esc = "%2C"
		default:
			continue
		}
		if start < i {
			_, _ = w.WriteString(value[start:i])
		}
		_, _ = w.WriteString(esc)
		start = i + 1
	}
	if start < len(value) {
		_, _ = w.WriteString(value[start:])
	}
}
