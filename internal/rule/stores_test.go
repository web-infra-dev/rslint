package rule_test

import (
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type countingCommentBackend struct {
	comments []*ast.CommentRange
	calls    int
}

func (b *countingCommentBackend) All() []*ast.CommentRange {
	b.calls++
	return b.comments
}

func makeComment(pos, end int, kind ast.Kind) *ast.CommentRange {
	return &ast.CommentRange{
		TextRange: core.NewTextRange(pos, end),
		Kind:      kind,
	}
}

func TestCommentStoreInRangeAndHasInRange(t *testing.T) {
	t.Parallel()

	t.Run("nil store and nil backend", func(t *testing.T) {
		t.Parallel()
		var nilStore *rule.CommentStore
		if got := nilStore.InRange(0, 10); got != nil {
			t.Fatalf("nilStore.InRange(0, 10) = %v, want nil", got)
		}
		if nilStore.HasInRange(0, 10) {
			t.Fatal("nilStore.HasInRange(0, 10) = true, want false")
		}
		zeroStore := &rule.CommentStore{}
		if got := zeroStore.InRange(0, 10); got != nil {
			t.Fatalf("zeroStore.InRange(0, 10) = %v, want nil", got)
		}
		if zeroStore.HasInRange(0, 10) {
			t.Fatal("zeroStore.HasInRange(0, 10) = true, want false")
		}
	})

	t.Run("empty or inverted span short-circuits before backend.All", func(t *testing.T) {
		t.Parallel()
		backend := &countingCommentBackend{
			comments: []*ast.CommentRange{
				makeComment(5, 10, ast.KindMultiLineCommentTrivia),
			},
		}
		store := rule.WrapCommentStore(backend)
		for _, span := range [][2]int{{0, 0}, {5, 5}, {10, 5}, {100, 0}, {-1, -1}} {
			if got := store.InRange(span[0], span[1]); got != nil {
				t.Fatalf("InRange(%d, %d) = %v, want nil", span[0], span[1], got)
			}
			if store.HasInRange(span[0], span[1]) {
				t.Fatalf("HasInRange(%d, %d) = true, want false", span[0], span[1])
			}
		}
		if backend.calls != 0 {
			t.Fatalf("backend.All called %d times on empty/inverted spans, want 0", backend.calls)
		}
	})

	t.Run("empty comment list", func(t *testing.T) {
		t.Parallel()
		backend := &countingCommentBackend{}
		store := rule.WrapCommentStore(backend)
		if got := store.InRange(0, 20); got != nil {
			t.Fatalf("InRange = %v, want nil", got)
		}
		if store.HasInRange(0, 20) {
			t.Fatal("HasInRange = true, want false")
		}
	})

	t.Run("exhaustive parity with utils.CommentsInSpan and utils.HasCommentInSpan", func(t *testing.T) {
		t.Parallel()
		comments := []*ast.CommentRange{
			makeComment(2, 6, ast.KindMultiLineCommentTrivia),
			makeComment(6, 10, ast.KindMultiLineCommentTrivia), // adjacent to previous
			makeComment(15, 22, ast.KindSingleLineCommentTrivia),
			makeComment(30, 35, ast.KindMultiLineCommentTrivia),
		}
		store := rule.WrapCommentStore(&countingCommentBackend{comments: comments})

		for start := range 41 {
			for end := range 41 {
				gotSlice := store.InRange(start, end)
				wantSlice := utils.CommentsInSpan(comments, start, end)
				if !slices.Equal(gotSlice, wantSlice) {
					t.Fatalf("InRange(%d, %d) = %v, want %v", start, end, gotSlice, wantSlice)
				}
				gotHas := store.HasInRange(start, end)
				wantHas := utils.HasCommentInSpan(comments, start, end)
				if gotHas != wantHas {
					t.Fatalf("HasInRange(%d, %d) = %v, want %v", start, end, gotHas, wantHas)
				}
				if gotHas != (len(gotSlice) > 0) {
					t.Fatalf("HasInRange(%d, %d) = %v disagrees with len(InRange) = %d", start, end, gotHas, len(gotSlice))
				}
			}
		}
	})
}
