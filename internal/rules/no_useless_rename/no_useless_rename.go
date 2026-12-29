package no_useless_rename

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_useless_rename.schema.json
var schemaJSON []byte

// https://eslint.org/docs/latest/rules/no-useless-rename

type options struct {
	ignoreDestructuring bool
	ignoreImport        bool
	ignoreExport        bool
}

func parseOptions(opts []any) options {
	out := options{}
	if len(opts) == 0 {
		return out
	}
	m, _ := opts[0].(map[string]any)
	if v, ok := m["ignoreDestructuring"].(bool); ok {
		out.ignoreDestructuring = v
	}
	if v, ok := m["ignoreImport"].(bool); ok {
		out.ignoreImport = v
	}
	if v, ok := m["ignoreExport"].(bool); ok {
		out.ignoreExport = v
	}
	return out
}

type noUselessRenameState struct {
	ctx                rule.RuleContext
	sourceText         string
	comments           []*ast.CommentRange
	commentsOk         bool
	assignmentPatterns utils.AssignmentPatternCache
}

func (s *noUselessRenameState) hasCommentInSpan(start, end int) bool {
	if start >= end {
		return false
	}
	if !s.commentsOk {
		if s.ctx.Comments != nil {
			s.comments = s.ctx.Comments.All()
		} else {
			s.comments = utils.CollectSourceFileComments(s.ctx.SourceFile)
		}
		s.commentsOk = true
	}
	return utils.HasCommentInSpan(s.comments, start, end)
}

// report emits a diagnostic on outerNode and, when requested, replaces the
// fix span [fixStartNode.Pos(), outerNode.End()) with the source text at
// keepNode. Passing spec.PropertyName as fixStartNode for import/export
// specifiers preserves any leading inline `type` modifier (and comments
// between `type` and PropertyName). keepThroughEnd retains the suffix from
// keepNode to outerNode's end (used for a binding default such as
// `{foo: foo = 1}`).
func (s *noUselessRenameState) report(
	outerNode *ast.Node,
	fixStartNode *ast.Node,
	displayName string,
	reportType string,
	keepNode *ast.Node,
	keepThroughEnd bool,
) {
	msg := rule.RuleMessage{
		Id:          "unnecessarilyRenamed",
		Description: reportType + " " + displayName + " unnecessarily renamed.",
	}
	outerRange := utils.TrimNodeTextRange(s.ctx.SourceFile, outerNode)
	if keepNode == nil {
		s.ctx.ReportRange(outerRange, msg)
		return
	}

	s.ctx.ReportRangeWithDeferredFixes(outerRange, msg, func() []rule.RuleFix {
		fixRange := outerRange
		if fixStartNode != nil && fixStartNode != outerNode {
			fixStart := utils.TrimNodeTextRange(s.ctx.SourceFile, fixStartNode).Pos()
			if fixStart > outerRange.Pos() && fixStart <= outerRange.End() {
				fixRange = core.NewTextRange(fixStart, outerRange.End())
			}
		}
		keepRange := utils.TrimNodeTextRange(s.ctx.SourceFile, keepNode)
		if keepThroughEnd {
			keepRange = core.NewTextRange(keepRange.Pos(), outerRange.End())
		}
		// Comments inside fixRange but outside keepRange would be lost by the
		// replacement, so the diagnostic remains intentionally unfixable.
		if s.hasCommentInSpan(fixRange.Pos(), keepRange.Pos()) ||
			s.hasCommentInSpan(keepRange.End(), fixRange.End()) {
			return nil
		}
		replacement := s.sourceText[keepRange.Pos():keepRange.End()]
		// When keeping a leading inline `type` modifier (e.g.
		// `import { type"foo" as foo }`), ensure the kept identifier does not
		// merge into the `type` token.
		if fixRange.Pos() > outerRange.Pos() {
			if prev, ok := utils.PreviousTokenBefore(s.ctx.SourceFile, outerNode, fixRange.Pos()); ok &&
				prev.End == fixRange.Pos() &&
				!utils.CanTokenTextsBeAdjacent(prev.Text, replacement) {
				replacement = " " + replacement
			}
		}
		return []rule.RuleFix{
			rule.RuleFixReplaceRange(fixRange, replacement),
		}
	})
}

// checkImport handles `import { foo as foo } from '...'`.
func (s *noUselessRenameState) checkImport(node *ast.Node) {
	spec := node.AsImportSpecifier()
	if spec.PropertyName == nil {
		return
	}
	importedName, ok := utils.GetStaticPropertyName(spec.PropertyName)
	if !ok {
		return
	}
	local := spec.Name()
	if importedName != local.AsIdentifier().Text {
		return
	}
	s.report(node, spec.PropertyName, importedName, "Import", local, false)
}

// checkExport handles `export { foo as foo }`.
func (s *noUselessRenameState) checkExport(node *ast.Node) {
	spec := node.AsExportSpecifier()
	if spec.PropertyName == nil {
		return
	}
	localName, ok := utils.GetStaticPropertyName(spec.PropertyName)
	if !ok {
		return
	}
	exportedName, ok := utils.GetStaticPropertyName(spec.Name())
	if !ok || localName != exportedName {
		return
	}
	s.report(node, spec.PropertyName, localName, "Export", spec.PropertyName, false)
}

// checkBindingElement handles declaration patterns such as
// `let {foo: foo} = value` and function parameters.
func (s *noUselessRenameState) checkBindingElement(node *ast.Node) {
	if node.Parent == nil || node.Parent.Kind != ast.KindObjectBindingPattern {
		return
	}
	element := node.AsBindingElement()
	if element.PropertyName == nil || element.PropertyName.Kind == ast.KindComputedPropertyName {
		return
	}
	keyName, ok := utils.GetStaticPropertyName(element.PropertyName)
	if !ok {
		return
	}
	bindingName := element.Name()
	if bindingName == nil || bindingName.Kind != ast.KindIdentifier ||
		keyName != bindingName.AsIdentifier().Text {
		return
	}
	// Retain any default initializer: `{foo: foo = 1}` becomes `{foo = 1}`.
	s.report(node, node, keyName, "Destructuring assignment", bindingName, true)
}

// checkAssignmentProperty checks object properties that sit in assignment
// patterns; ordinary object literals are filtered out lazily only when the key
// and value names match.
func (s *noUselessRenameState) checkAssignmentProperty(node *ast.Node) {
	property := node.AsPropertyAssignment()
	nameNode := property.Name()
	if nameNode == nil || nameNode.Kind == ast.KindComputedPropertyName {
		return
	}
	keyName, ok := utils.GetStaticPropertyName(nameNode)
	if !ok || property.Initializer == nil {
		return
	}

	// A default initializer is represented as BinaryExpression(=). Parentheses
	// around the renamed identifier are otherwise transparent for comparison.
	initializer := property.Initializer
	targetIdentifier := initializer
	hasDefault := false
	if targetIdentifier.Kind == ast.KindBinaryExpression {
		binary := targetIdentifier.AsBinaryExpression()
		if binary.OperatorToken != nil && binary.OperatorToken.Kind == ast.KindEqualsToken {
			hasDefault = true
			targetIdentifier = binary.Left
		}
	}
	leftParenthesized := hasDefault && targetIdentifier.Kind == ast.KindParenthesizedExpression
	targetIdentifier = ast.SkipParentheses(targetIdentifier)
	if targetIdentifier == nil || targetIdentifier.Kind != ast.KindIdentifier ||
		keyName != targetIdentifier.AsIdentifier().Text {
		return
	}
	if !s.assignmentPatterns.IsInAssignmentPattern(node) {
		return
	}

	// `{foo: (foo) = value}` cannot become a shorthand property while keeping
	// the parentheses, matching ESLint's diagnostic-without-fix behavior.
	if leftParenthesized {
		s.report(node, node, keyName, "Destructuring assignment", nil, false)
		return
	}
	keepNode := targetIdentifier
	if hasDefault {
		keepNode = initializer
	}
	s.report(node, node, keyName, "Destructuring assignment", keepNode, false)
}

var NoUselessRenameRule = rule.Rule{
	Name:   "no-useless-rename",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, optionsAny []any) rule.RuleListeners {
		opts := parseOptions(optionsAny)
		if opts.ignoreDestructuring && opts.ignoreImport && opts.ignoreExport {
			return nil
		}

		state := &noUselessRenameState{
			ctx:        ctx,
			sourceText: ctx.SourceFile.Text(),
		}
		listeners := make(rule.RuleListeners, 4)
		if !opts.ignoreImport {
			listeners[ast.KindImportSpecifier] = state.checkImport
		}
		if !opts.ignoreExport {
			listeners[ast.KindExportSpecifier] = state.checkExport
		}
		if !opts.ignoreDestructuring {
			listeners[ast.KindBindingElement] = state.checkBindingElement
			listeners[ast.KindPropertyAssignment] = state.checkAssignmentProperty
		}
		return listeners
	},
}
