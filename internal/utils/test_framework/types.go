package test_framework

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// FnKind classifies a parsed test-framework call without encoding one
// framework's root names or aliases. Framework parsers may define additional
// values for assertion and namespace APIs.
type FnKind string

const (
	FnKindDescribe FnKind = "describe"
	FnKindHook     FnKind = "hook"
	FnKindTest     FnKind = "test"
	FnKindUnknown  FnKind = "unknown"
)

// ReferenceMode records whether a test API was resolved as a global or as an
// import/require binding from a framework module.
type ReferenceMode string

const (
	ReferenceModeGlobal ReferenceMode = "global"
	ReferenceModeImport ReferenceMode = "import"
)

// MemberEntry describes one segment in a test API member chain.
//
// Call records the first CallExpression applied to this segment — either a
// direct invocation of the segment itself or, when TaggedTemplate is non-nil,
// the call applied to that tagged template (e.g. `it.each`table`('name', fn)`).
// Subsequent chained calls (such as `expect(x).toBe(true)(false)` or
// `test.each(cases)('name', fn)`) never overwrite an existing Call.
type MemberEntry struct {
	Name           string
	Node           *ast.Node
	Call           *ast.Node
	TaggedTemplate *ast.Node
}

// ParsedCall is the framework-neutral portion of a parsed test API call.
// Framework parsers own root/member validation and may embed this type to add
// matcher or framework-specific metadata.
type ParsedCall struct {
	Name          string
	LocalName     string
	Kind          FnKind
	Members       []string
	MemberEntries []MemberEntry
	Head          ParsedCallHead
}

// HooksOrder is the order setup/teardown hooks are expected to be declared in,
// used by prefer-hooks-in-order. Jest and Rstest expose the same four hooks in
// the same order; frameworks that differ should not reuse this.
//
// Rstest source: rstest c4b67c72 packages/core/src/types/api.ts:244-255
// (RunnerAPI) and packages/core/globals.d.ts; @rstest/playwright re-exports the
// same four (packages/playwright/src/index.ts:2-9). Rstest's onTestFinished and
// onTestFailed are deliberately absent: they are execution-time APIs called
// inside a test body, so they must not parse as hooks.
var HooksOrder = []string{"beforeAll", "beforeEach", "afterEach", "afterAll"}

// IsHookName reports whether name is one of HooksOrder.
func IsHookName(name string) bool {
	return slices.Contains(HooksOrder, name)
}

// SourceFileMentionsHook reports whether any HooksOrder name, or any of
// aliases, appears in sourceFile. A hook registration spells its name somewhere
// in the file even through an import rename, a const alias or a namespace
// member; aliases are the extra names a framework's configuration maps to a
// hook, which need not appear alongside the hook's own name. A file that
// mentions none of them has no hook registrations.
func SourceFileMentionsHook(sourceFile *ast.SourceFile, aliases ...string) bool {
	if sourceFile == nil {
		return false
	}
	if utils.SourceFileMayHaveAnyIdentifier(sourceFile, HooksOrder...) {
		return true
	}
	return utils.SourceFileMayHaveAnyIdentifier(sourceFile, aliases...)
}

// SourceFileMentionsHookInContext is the adaptive file-cached equivalent of
// [SourceFileMentionsHook].
func SourceFileMentionsHookInContext(ctx rule.RuleContext, aliases ...string) bool {
	if ctx.SourceFile == nil {
		return false
	}
	if utils.SourceFileMayHaveAnyIdentifierInContext(ctx, HooksOrder...) {
		return true
	}
	return utils.SourceFileMayHaveAnyIdentifierInContext(ctx, aliases...)
}

// HookOrderIndex returns the expected declaration order index for a hook name,
// or -1 if it is not a hook.
func HookOrderIndex(name string) int {
	return slices.Index(HooksOrder, name)
}

// IsCallOfKind reports whether parsed resolved to one of kinds. Framework
// adapters own which parser or analysis entry point supplies parsed; this
// helper owns what the kind comparison means. An empty kinds list is false
// rather than "any kind", so a caller that forgets its arguments does not
// silently match everything.
func IsCallOfKind(parsed *ParsedCall, kinds ...FnKind) bool {
	if parsed == nil || len(kinds) == 0 {
		return false
	}
	return slices.Contains(kinds, parsed.Kind)
}

type ParsedCallHead struct {
	Type     ReferenceMode
	Local    ParsedCallHeadEntry
	Original ParsedCallHeadEntry
}

type ParsedCallHeadEntry struct {
	Value string
	Node  *ast.Node
}
