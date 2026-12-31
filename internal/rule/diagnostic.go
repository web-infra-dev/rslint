package rule

import (
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
)

// trimNodeTextRange returns node's span with leading trivia stripped while
// guaranteeing a valid node.Loc never inverts past node.End().
// Keep in sync with utils.TrimNodeTextRange (internal/rule cannot import
// internal/utils).
func trimNodeTextRange(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	pos, end := node.Pos(), node.End()
	if pos < 0 || pos >= end {
		return core.NewTextRange(pos, end)
	}
	// Compare the kind range inline to avoid the out-of-line //go:linkname
	// ast.IsJSDocNode shim.
	if node.Kind == ast.KindJsxText || node.Kind == ast.KindJsxTextAllWhiteSpaces ||
		(node.Kind >= ast.KindFirstJSDocNode && node.Kind <= ast.KindLastJSDocNode) {
		text := sourceFile.Text()
		limit := min(end, len(text))
		for pos < limit {
			r, size := utf8.DecodeRuneInString(text[pos:limit])
			if !isNodeTrimWhitespace(r) {
				break
			}
			pos += size
		}
		return core.NewTextRange(pos, end)
	}
	trimmedPos := scanner.GetTokenPosOfNode(node, sourceFile, false)
	if trimmedPos > end {
		trimmedPos = end
	}
	return core.NewTextRange(trimmedPos, end)
}

// isNodeTrimWhitespace matches tsgo's stringutil.IsWhiteSpaceLike without
// invoking comment or merge-conflict trivia skipping.
func isNodeTrimWhitespace(r rune) bool {
	switch r {
	case ' ', '\t', '\v', '\f', '\n', '\r',
		0x0085, 0x00A0, 0x1680,
		0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005,
		0x2006, 0x2007, 0x2008, 0x2009, 0x200A, 0x200B,
		0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return false
}

type RuleMessage struct {
	Id          string
	Description string
	// Data exposes the placeholder values that were substituted into
	// Description (e.g. ESLint's `report({ data: { type } })`). Downstream
	// reporters / IDE clients can use this for structured access. Optional —
	// rules that don't carry placeholders may leave it nil.
	Data map[string]string
}

type RuleFix struct {
	Text  string
	Range core.TextRange
}

func RuleFixInsertBefore(file *ast.SourceFile, node *ast.Node, text string) RuleFix {
	trimmed := trimNodeTextRange(file, node)
	return RuleFix{
		Text:  text,
		Range: trimmed.WithEnd(trimmed.Pos()),
	}
}
func RuleFixInsertAfter(node *ast.Node, text string) RuleFix {
	return RuleFix{
		Text:  text,
		Range: node.Loc.WithPos(node.End()),
	}
}
func RuleFixReplace(file *ast.SourceFile, node *ast.Node, text string) RuleFix {
	return RuleFixReplaceRange(trimNodeTextRange(file, node), text)
}
func RuleFixReplaceRange(textRange core.TextRange, text string) RuleFix {
	return RuleFix{
		Text:  text,
		Range: textRange,
	}
}
func RuleFixRemove(file *ast.SourceFile, node *ast.Node) RuleFix {
	return RuleFixReplace(file, node, "")
}
func RuleFixRemoveRange(textRange core.TextRange) RuleFix {
	return RuleFixReplaceRange(textRange, "")
}

type RuleSuggestion struct {
	Message  RuleMessage
	FixesArr []RuleFix
}

func (s RuleSuggestion) Fixes() []RuleFix {
	return s.FixesArr
}

// DiagnosticOrigin identifies the subsystem that produced a diagnostic.
// Its zero value is a lint diagnostic so existing rule and plugin producers
// remain source-compatible; TypeScript producers must opt in explicitly.
type DiagnosticOrigin uint8

const (
	DiagnosticOriginLint DiagnosticOrigin = iota
	DiagnosticOriginTypeScript
	DiagnosticOriginPluginFailure
)

type RuleDiagnostic struct {
	Range    core.TextRange
	RuleName string
	Message  RuleMessage
	// nil if no fixes were provided
	FixesPtr *[]RuleFix
	// nil if no suggestions were provided
	Suggestions *[]RuleSuggestion
	// SourceFile is the file this diagnostic anchors to. It is the
	// ast.SourceFileLike interface (Text + ECMALineMap) rather than a
	// concrete *ast.SourceFile so completed pipeline observations and
	// ESLint-plugin diagnostics can retain only text and still render
	// line/column through the scanner. Native reporters supply their original
	// source frame; a consumer may project it to text once source identity is
	// no longer needed.
	SourceFile ast.SourceFileLike
	// FilePath is the diagnostic's file name. Stored separately because
	// ast.SourceFileLike exposes no FileName(); native diagnostics set it
	// from SourceFile.FileName(), plugin diagnostics from the wire path.
	FilePath string
	Severity DiagnosticSeverity
	Origin   DiagnosticOrigin
	// PreFormatted indicates that Message.Description already contains
	// structured formatting (e.g. indented continuation lines from tsc diagnostics).
	// The renderer will use a simple 2-space indent instead of the │ border style.
	PreFormatted bool
}

func (d RuleDiagnostic) Fixes() []RuleFix {
	if d.FixesPtr == nil {
		return []RuleFix{}
	}
	return *d.FixesPtr
}
