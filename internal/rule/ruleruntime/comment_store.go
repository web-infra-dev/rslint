package ruleruntime

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

var _ rule.CommentStoreBackend = (*CommentStore)(nil)

// CommentStore owns the canonical comment list for one linted source file.
//
// Collection is lazy because most rule/file pairs never inspect comments.
// All returns the same read-only, source-ordered slice after the first call.
// A CommentStore belongs to one lintFile invocation and is therefore used
// serially by that file's rule initializers and listeners.
type CommentStore struct {
	sourceFile *ast.SourceFile
	comments   []*ast.CommentRange
	scanned    bool
}

func newCommentStore(sourceFile *ast.SourceFile) *CommentStore {
	return &CommentStore{sourceFile: sourceFile}
}

func NewCommentStore(sourceFile *ast.SourceFile) *rule.CommentStore {
	return rule.WrapCommentStore(newCommentStore(sourceFile))
}

// All returns every real line or block comment in the source file, ordered by
// source position and deduplicated. Treat the returned slice as read-only.
func (s *CommentStore) All() []*ast.CommentRange {
	if s == nil || s.scanned {
		if s == nil {
			return nil
		}
		return s.comments
	}
	s.scanned = true
	s.comments = utils.CollectSourceFileComments(s.sourceFile)
	return s.comments
}
