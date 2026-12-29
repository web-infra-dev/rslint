package ruleruntime

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

var _ rule.DisableManagerBackend = (*DisableManager)(nil)

// blockEvent represents a single block-level disable or enable event at a
// source byte position, ordered by a monotonically increasing sequence number.
type blockEvent struct {
	pos       int
	seq       int
	isDisable bool // true = disable, false = enable
}

// directiveKind represents the type of an inline directive comment.
type directiveKind int

const (
	directiveNone     directiveKind = iota
	directiveBlock                  // rslint-disable / eslint-disable (block)
	directiveEnable                 // rslint-enable / eslint-enable
	directiveLine                   // rslint-disable-line / eslint-disable-line
	directiveNextLine               // rslint-disable-next-line / eslint-disable-next-line
)

var disableDirectiveLabels = [...]struct {
	label string
	kind  directiveKind
}{
	{"disable", directiveBlock},
	{"enable", directiveEnable},
	{"disable-line", directiveLine},
	{"disable-next-line", directiveNextLine},
}

// An omitted list disables all rules. Empty names never appear in a parsed list.
const allLineRules = ""

// DisableManager tracks which rules are disabled at different locations in a file
type DisableManager struct {
	sourceFile            *ast.SourceFile
	comments              *rule.CommentStore
	parsed                bool
	nextBlockSeq          int
	wildcardEvents        []blockEvent            // wildcard block disable/enable events in source order
	ruleEvents            map[string][]blockEvent // per-rule block disable/enable events in source order
	lineDisabledRules     map[int][]string        // Rules disabled for specific lines
	nextLineDisabledRules map[int][]string        // Rules disabled for the next line
}

// NewDisableManager creates a manager whose directives are parsed on the first
// disable check. The manager does not materialize comments without a directive.
func NewDisableManager(sourceFile *ast.SourceFile, comments *rule.CommentStore) *rule.DisableManager {
	return rule.WrapDisableManager(&DisableManager{
		sourceFile: sourceFile,
		comments:   comments,
	})
}

func (dm *DisableManager) ensureParsed() {
	if dm == nil || dm.parsed {
		return
	}
	dm.parsed = true
	if dm.sourceFile == nil || !mayContainDisableDirective(dm.sourceFile.Text()) {
		return
	}
	dm.parseDirectives(dm.comments.All())
}

func mayContainDisableDirective(text string) bool {
	const marker = "lint-"
	for searchStart := 0; searchStart < len(text); {
		offset := strings.Index(text[searchStart:], marker)
		if offset < 0 {
			return false
		}
		start := searchStart + offset
		if start >= 2 {
			prefix := text[start-2 : start]
			rest := text[start+len(marker):]
			if (prefix == "rs" || prefix == "es") &&
				(strings.HasPrefix(rest, "disable") || strings.HasPrefix(rest, "enable")) {
				return true
			}
		}
		searchStart = start + len(marker)
	}
	return false
}

// parseDirectives parses disable/enable directive comments from the source text.
// Both rslint- and eslint- prefixed directives are recognized.
func (dm *DisableManager) parseDirectives(comments []*ast.CommentRange) {
	if dm.sourceFile.Text() == "" || len(comments) == 0 {
		return
	}

	text := dm.sourceFile.Text()

	for _, comment := range comments {
		kind, rules := matchDirective(utils.CommentValue(text, comment))
		switch kind {
		case directiveLine:
			lineNum := scanner.GetECMALineOfPosition(dm.sourceFile, comment.Pos())
			if comment.Kind == ast.KindMultiLineCommentTrivia && scanner.GetECMALineOfPosition(dm.sourceFile, comment.End()) != lineNum {
				continue
			}
			if dm.lineDisabledRules == nil {
				dm.lineDisabledRules = make(map[int][]string)
			}
			if len(rules) == 0 {
				dm.lineDisabledRules[lineNum] = append(dm.lineDisabledRules[lineNum], allLineRules)
			} else {
				dm.lineDisabledRules[lineNum] = append(dm.lineDisabledRules[lineNum], rules...)
			}
		case directiveNextLine:
			nextLineNum := scanner.GetECMALineOfPosition(dm.sourceFile, comment.End()) + 1
			if dm.nextLineDisabledRules == nil {
				dm.nextLineDisabledRules = make(map[int][]string)
			}
			if len(rules) == 0 {
				dm.nextLineDisabledRules[nextLineNum] = append(dm.nextLineDisabledRules[nextLineNum], allLineRules)
			} else {
				dm.nextLineDisabledRules[nextLineNum] = append(dm.nextLineDisabledRules[nextLineNum], rules...)
			}
		case directiveBlock, directiveEnable:
			if comment.Kind != ast.KindMultiLineCommentTrivia {
				continue
			}
			dm.recordBlockDirective(comment.Pos(), kind == directiveBlock, rules)
		}
	}
}

func (dm *DisableManager) recordBlockDirective(pos int, isDisable bool, rules []string) {
	seq := dm.nextBlockSeq
	dm.nextBlockSeq++
	ev := blockEvent{pos: pos, seq: seq, isDisable: isDisable}
	if len(rules) == 0 {
		dm.wildcardEvents = append(dm.wildcardEvents, ev)
		return
	}
	if dm.ruleEvents == nil {
		dm.ruleEvents = make(map[string][]blockEvent)
	}
	for _, r := range rules {
		existing := dm.ruleEvents[r]
		if len(existing) > 0 && existing[len(existing)-1].seq == seq {
			continue
		}
		dm.ruleEvents[r] = append(existing, ev)
	}
}

// matchDirective checks if a comment content string is a disable/enable directive.
// Returns the directive kind and any specified rule names.
func matchDirective(commentContent string) (directiveKind, []string) {
	// Trailing whitespace can complete the separator for an empty description.
	commentContent = commentContent[ecmascript.SkipLeadingWhitespace(commentContent, 0, len(commentContent)):]
	suffix, ok := strings.CutPrefix(commentContent, "eslint-")
	if !ok {
		suffix, ok = strings.CutPrefix(commentContent, "rslint-")
		if !ok {
			return directiveNone, nil
		}
	}

	for _, directive := range disableDirectiveLabels {
		if value, ok := cutDirectiveLabel(suffix, directive.label); ok {
			return directive.kind, parseRuleNames(value)
		}
	}
	return directiveNone, nil
}

// parseRuleNames reads the comma-separated rule names before any description.
func parseRuleNames(rulesStr string) []string {
	if end := findDirectiveJustification(rulesStr, 0, len(rulesStr)); end >= 0 {
		rulesStr = rulesStr[:end]
	}
	var rules []string
	for rule := range strings.SplitSeq(rulesStr, ",") {
		start, end := trimECMAScriptWhitespaceRange(rule, 0, len(rule))
		start, end = stripMatchingQuoteRange(rule, start, end)
		if start < end {
			rules = append(rules, rule[start:end])
		}
	}
	return rules
}

// IsRuleDisabled checks if a rule is disabled at the given position
func (dm *DisableManager) IsRuleDisabled(ruleName string, pos int) bool {
	if dm == nil || dm.sourceFile == nil {
		return false
	}
	dm.ensureParsed()
	hasBlock := len(dm.wildcardEvents) > 0 || len(dm.ruleEvents) > 0
	hasLine := len(dm.lineDisabledRules) > 0 || len(dm.nextLineDisabledRules) > 0
	if !hasBlock && !hasLine {
		return false
	}

	// Check block disable/enable directives by byte position without UTF-16 conversion.
	if hasBlock && dm.isBlockDisabled(ruleName, pos) {
		return true
	}

	if !hasLine {
		return false
	}

	line := scanner.GetECMALineOfPosition(dm.sourceFile, pos)

	// Check if rule is disabled for this specific line
	if lineRules, exists := dm.lineDisabledRules[line]; exists {
		for _, disabledRule := range lineRules {
			if disabledRule == ruleName || disabledRule == allLineRules {
				return true
			}
		}
	}

	// Check if rule is disabled for this line via next-line directive
	if nextLineRules, exists := dm.nextLineDisabledRules[line]; exists {
		for _, disabledRule := range nextLineRules {
			if disabledRule == ruleName || disabledRule == allLineRules {
				return true
			}
		}
	}

	return false
}

// lastBlockEventAtOrBefore returns the last event in sorted slice events whose
// pos <= pos (using upper-bound binary search so same-pos ties pick the latest
// directive in source order).
func lastBlockEventAtOrBefore(events []blockEvent, pos int) (blockEvent, bool) {
	lo, hi := 0, len(events)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if events[mid].pos <= pos {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		return blockEvent{}, false
	}
	return events[lo-1], true
}

// isBlockDisabled determines whether a rule is disabled at byte position pos by
// comparing the latest wildcard and rule-specific block events at or before pos.
func (dm *DisableManager) isBlockDisabled(ruleName string, pos int) bool {
	if pos < 0 {
		pos = 0
	}
	wEv, hasW := lastBlockEventAtOrBefore(dm.wildcardEvents, pos)
	var rEv blockEvent
	var hasR bool
	if dm.ruleEvents != nil {
		if events := dm.ruleEvents[ruleName]; len(events) > 0 {
			rEv, hasR = lastBlockEventAtOrBefore(events, pos)
		}
	}
	if hasR && (!hasW || rEv.seq > wEv.seq) {
		return rEv.isDisable
	}
	if hasW {
		return wEv.isDisable
	}
	return false
}
