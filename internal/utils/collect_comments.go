package utils

import (
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

// CollectSourceFileComments returns every real line or block comment in
// sourceFile, ordered by source position and deduplicated.
func CollectSourceFileComments(sourceFile *ast.SourceFile) []*ast.CommentRange {
	if sourceFile == nil {
		return nil
	}
	text := sourceFile.Text()
	// Every comment recognized by the TypeScript scanner starts with one of
	// these byte pairs. False positives in strings, templates, regexes, or JSX
	// only take the established slow path; an absence proves there is no
	// comment and avoids materializing the file's token tree.
	if !mayContainComment(text) {
		return nil
	}

	var comments []*ast.CommentRange
	ForEachComment(sourceFile.AsNode(), func(comment *ast.CommentRange) {
		comments = append(comments, comment)
	}, sourceFile)

	// ForEachComment can surface the same physical comment twice (once as a
	// token's trailing range, once as the next token's leading range) and does
	// not guarantee source order.
	sort.Slice(comments, func(i, j int) bool {
		return comments[i].Pos() < comments[j].Pos()
	})
	return slices.CompactFunc(comments, func(a, b *ast.CommentRange) bool {
		return a.Pos() == b.Pos() && a.End() == b.End()
	})
}

func mayContainComment(text string) bool {
	for searchStart := 0; searchStart < len(text); {
		offset := strings.IndexByte(text[searchStart:], '/')
		if offset < 0 {
			return false
		}
		slash := searchStart + offset
		if slash+1 < len(text) && (text[slash+1] == '/' || text[slash+1] == '*') {
			return true
		}
		searchStart = slash + 1
	}
	return false
}
