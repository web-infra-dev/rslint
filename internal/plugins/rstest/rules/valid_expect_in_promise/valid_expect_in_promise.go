package valid_expect_in_promise

import (
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	rstestUtils "github.com/web-infra-dev/rslint/internal/plugins/rstest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
	shared "github.com/web-infra-dev/rslint/internal/utils/test_framework/rules/valid_expect_in_promise"
)

// sourceMayContainPromiseChain reports whether the file contains a call accepted
// by testFramework.IsPromiseChainCall, which recognizes `then`, `catch` and
// `finally` reached either as a property access or as a bracket access keyed by
// a string or no-substitution template literal (including parenthesized keys
// and escaped spellings).
//
// Verbatim occurrences of `catch` and `finally` immediately following `}` (past
// whitespace) are `try`/`catch`/`finally` keywords rather than member accesses
// and do not open the AST walk. Backslash escapes that cannot decode to any
// promise-chain member name (such as `\n`, `\t`, `/\d+/`) are likewise skipped
// without allocating SourceFile's identifier table or walking the AST.
func sourceMayContainPromiseChain(sourceFile *ast.SourceFile) bool {
	if sourceFile == nil || sourceFile.AsNode().Kind != ast.KindSourceFile {
		return true
	}
	if len(sourceFile.Diagnostics()) != 0 || len(sourceFile.JSDocDiagnostics()) != 0 {
		return nodeContainsPromiseChain(sourceFile.AsNode())
	}
	text := sourceFile.Text()
	if hasPromiseMemberVerbatim(text, "then", false) ||
		hasPromiseMemberVerbatim(text, "catch", true) ||
		hasPromiseMemberVerbatim(text, "finally", true) ||
		utils.SourceTextMayContainEscapedIdentifier(text, promiseChainMemberNames[:]...) {
		return nodeContainsPromiseChain(sourceFile.AsNode())
	}
	return false
}

func hasPromiseMemberVerbatim(text string, name string, skipTryBlockKeyword bool) bool {
	offset := 0
	for {
		rel := strings.Index(text[offset:], name)
		if rel < 0 {
			return false
		}
		idx := offset + rel
		end := idx + len(name)
		if (end == len(text) || !isASCIIIdentPart(text[end])) &&
			(idx == 0 || !isASCIIIdentPart(text[idx-1])) {
			if !skipTryBlockKeyword || !precededByCloseBrace(text, idx) {
				return true
			}
		}
		offset = idx + 1
	}
}

func isASCIIIdentPart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func precededByCloseBrace(text string, idx int) bool {
	crossedNewline := false
	for p := idx - 1; p >= 0; p-- {
		switch text[p] {
		case ' ', '\t':
		case '\n', '\r':
			crossedNewline = true
		case '}':
			if !crossedNewline {
				return true
			}
			return !lineHasSingleLineCommentBefore(text, p)
		default:
			return false
		}
	}
	return false
}

// lineHasSingleLineCommentBefore reports whether the line containing bracePos
// has any single-line comment opener (`//`, Annex-B `<!--` / `-->`, or a
// file-start `#!` shebang) before bracePos. When true, the `}` may belong to
// a comment rather than a `try`/`catch` block (e.g. `promise. // }\ncatch(fn)`).
func lineHasSingleLineCommentBefore(text string, bracePos int) bool {
	lineStart := bracePos
	for lineStart > 0 {
		b := text[lineStart-1]
		if b == '\n' || b == '\r' {
			break
		}
		// UTF-8 Line Separator (U+2028 = E2 80 A8) and Paragraph Separator (U+2029 = E2 80 A9).
		if (b == 0xA8 || b == 0xA9) && lineStart >= 3 && text[lineStart-2] == 0x80 && text[lineStart-3] == 0xE2 {
			break
		}
		lineStart--
	}
	line := text[lineStart:bracePos]
	if lineStart == 0 && strings.HasPrefix(line, "#!") {
		return true
	}
	return strings.Contains(line, "//") ||
		strings.Contains(line, "<!--") ||
		strings.Contains(line, "-->")
}

var promiseChainMemberNames = [...]string{"then", "catch", "finally"}

func nodeContainsPromiseChain(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if testFramework.IsPromiseChainCall(node) {
		return true
	}
	// ForEachChild reports whether any visit returned true, so passing the
	// recursion itself keeps the walk free of a capturing closure.
	return node.ForEachChild(nodeContainsPromiseChain)
}

var ValidExpectInPromiseRule = shared.NewRule(shared.Config{
	Name:               "rstest/valid-expect-in-promise",
	MessageDescription: "This promise should either be returned or awaited to ensure the assertions in its chain are called",
	Prepare: func(ctx rule.RuleContext) shared.Runtime {
		if !sourceMayContainPromiseChain(ctx.SourceFile) {
			return shared.Runtime{}
		}
		analysis := rstestUtils.GetRstestCallAnalysis(ctx)
		return shared.Runtime{
			TestCallbackFunctions: analysis.Callbacks().Functions,
			IsAssertionCall: func(node *ast.Node) bool {
				return analysis.IsExpectCall(node) || analysis.IsAssertCall(node)
			},
			IsAsyncAssertionSink: func(callNode, value *ast.Node) bool {
				if callNode == nil || callNode.Kind != ast.KindCallExpression {
					return false
				}
				top := rstestUtils.FindTopMostCallExpression(callNode)
				parsed := analysis.ParseExpectCall(top)
				if parsed == nil ||
					(!slices.Contains(parsed.Modifiers, "resolves") &&
						!slices.Contains(parsed.Modifiers, "rejects")) ||
					parsed.Head == nil || parsed.Head.AsCallExpression().Arguments == nil ||
					len(parsed.Head.AsCallExpression().Arguments.Nodes) == 0 {
					return false
				}
				return utils.SkipAssertionsAndParens(parsed.Head.AsCallExpression().Arguments.Nodes[0]) ==
					utils.SkipAssertionsAndParens(value)
			},
		}
	},
})
