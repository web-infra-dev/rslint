package output

import (
	"bufio"
	"bytes"
	"encoding/json"
)

type jsonLocation struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

type jsonRange struct {
	Start jsonLocation `json:"start"`
	End   jsonLocation `json:"end"`
}

type jsonDiagnostic struct {
	RuleName string    `json:"ruleName"`
	Message  string    `json:"message"`
	FilePath string    `json:"filePath"`
	Range    jsonRange `json:"range"`
	Severity string    `json:"severity"`
}

type jsonLineFormatter struct {
	row jsonDiagnostic
	buf bytes.Buffer
	enc *json.Encoder
}

func newJSONLineFormatter() *jsonLineFormatter {
	f := &jsonLineFormatter{}
	f.enc = json.NewEncoder(&f.buf)
	return f
}

func (*jsonLineFormatter) begin(_ *bufio.Writer, _ Report, _ bool) error { return nil }

func (f *jsonLineFormatter) diagnostic(w *bufio.Writer, diagnostic *Diagnostic, relativePath string) error {
	if f.enc == nil {
		f.enc = json.NewEncoder(&f.buf)
	}
	f.row = jsonDiagnostic{
		RuleName: diagnostic.RuleName,
		Message:  diagnostic.Message,
		FilePath: relativePath,
		Range: jsonRange{
			Start: jsonLocation{Line: diagnostic.Start.Line + 1, Column: diagnostic.Start.Column + 1},
			End:   jsonLocation{Line: diagnostic.End.Line + 1, Column: diagnostic.End.Column + 1},
		},
		Severity: diagnostic.Severity.String(),
	}

	f.buf.Reset()
	if err := f.enc.Encode(&f.row); err != nil {
		return err
	}
	_, err := w.Write(f.buf.Bytes())
	return err
}

func (*jsonLineFormatter) finish(_ *bufio.Writer, _ Report) error { return nil }
