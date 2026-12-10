package output

import (
	"bufio"
	"errors"
	"io"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

const outputBufferSize = 4096 * 100

type Options struct {
	Format           Format
	CurrentDirectory tspath.RootedDirectoryPath
	CaseSensitivity  tspath.CaseSensitivity
	Quiet            bool
	ColorEnabled     bool
}

type formatter interface {
	begin(w *bufio.Writer, report Report, hasVisibleDiagnostics bool) error
	diagnostic(w *bufio.Writer, diagnostic *Diagnostic, relativePath string) error
	finish(w *bufio.Writer, report Report) error
}

type stickyErrorWriter struct {
	dst io.Writer
	err error
}

func (w *stickyErrorWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.dst.Write(p)
	if err != nil {
		w.err = err
	}
	return n, err
}

// bufferedSinkWriter adapts a *bufio.Writer for streaming encoders while
// keeping destination write-error ownership in Render's stickyErrorWriter and
// bufio.Writer.Flush, matching the other formatters.
type bufferedSinkWriter struct {
	dst *bufio.Writer
}

func (w *bufferedSinkWriter) Write(p []byte) (int, error) {
	_, _ = w.dst.Write(p)
	return len(p), nil
}

func Render(dst io.Writer, report Report, options Options) error {
	if options.Format == FormatDefault && !report.hasSummary {
		return errors.New("default output requires a report summary")
	}
	selected, err := newFormatter(options)
	if err != nil {
		return err
	}

	// Validate every visible diagnostic before writing anything. A malformed
	// diagnostic must not leave a partial machine-readable report (for example,
	// an unterminated GitLab JSON array) in the destination.
	hasVisible := false
	for i := range report.diagnostics {
		diagnostic := &report.diagnostics[i]
		if !isVisible(diagnostic, options.Quiet) {
			continue
		}
		if err := validateDiagnostic(diagnostic, options.Format == FormatDefault); err != nil {
			return err
		}
		hasVisible = true
	}

	sink := stickyErrorWriter{dst: dst}
	w := bufio.NewWriterSize(&sink, outputBufferSize)
	if err := selected.begin(w, report, hasVisible); err != nil {
		return finishAfterFormatterError(err, w, &sink)
	}
	if sink.err != nil {
		return sink.err
	}

	var lastPath, relativePath string
	for i := range report.diagnostics {
		diagnostic := &report.diagnostics[i]
		if !isVisible(diagnostic, options.Quiet) {
			continue
		}
		if diagnostic.FilePath != lastPath {
			lastPath = diagnostic.FilePath
			relativePath = tspath.ConvertToRelativePath(lastPath, options.CurrentDirectory, options.CaseSensitivity)
		}

		if err := selected.diagnostic(w, diagnostic, relativePath); err != nil {
			return finishAfterFormatterError(err, w, &sink)
		}
		if sink.err != nil {
			return sink.err
		}
		if w.Available() < 4096 {
			if err := w.Flush(); err != nil {
				return err
			}
		}
	}

	if err := selected.finish(w, report); err != nil {
		return finishAfterFormatterError(err, w, &sink)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	return sink.err
}

func finishAfterFormatterError(err error, w *bufio.Writer, sink *stickyErrorWriter) error {
	if sink.err != nil {
		return sink.err
	}
	if flushErr := w.Flush(); flushErr != nil {
		return errors.Join(err, flushErr)
	}
	return err
}

func isVisible(diagnostic *Diagnostic, quiet bool) bool {
	return !quiet || diagnostic.Severity == SeverityError
}

func newFormatter(options Options) (formatter, error) {
	switch options.Format {
	case FormatDefault:
		return &defaultFormatter{colors: newColorScheme(options.ColorEnabled)}, nil
	case FormatJSONLine:
		return newJSONLineFormatter(), nil
	case FormatGitHub:
		return githubFormatter{}, nil
	case FormatGitLab:
		return newGitLabFormatter(), nil
	default:
		return nil, errors.New("unsupported output format " + options.Format.String())
	}
}
