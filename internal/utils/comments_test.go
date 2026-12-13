// cspell:ignore eslintfoo exportedfoo globalfoo globalsfoo

package utils

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

func TestIsDirectiveComment(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		kind         ast.Kind
		trimmedValue string
		want         bool
	}{
		// Positive block-comment cases
		{"block eslint-disable", ast.KindMultiLineCommentTrivia, "eslint-disable", true},
		{"block eslint-disable rule", ast.KindMultiLineCommentTrivia, "eslint-disable no-console", true},
		{"block eslint-enable", ast.KindMultiLineCommentTrivia, "eslint-enable", true},
		{"block eslint-env", ast.KindMultiLineCommentTrivia, "eslint-env browser", true},
		{"block eslint space", ast.KindMultiLineCommentTrivia, "eslint foo", true},
		{"block eslint bare space", ast.KindMultiLineCommentTrivia, "eslint ", true},
		{"block global space", ast.KindMultiLineCommentTrivia, "global foo", true},
		{"block globals space", ast.KindMultiLineCommentTrivia, "globals foo", true},
		{"block exported space", ast.KindMultiLineCommentTrivia, "exported foo", true},
		{"block rslint-disable", ast.KindMultiLineCommentTrivia, "rslint-disable", true},
		{"block rslint-enable", ast.KindMultiLineCommentTrivia, "rslint-enable no-console", true},

		// Negative block-comment cases
		{"block eslintfoo", ast.KindMultiLineCommentTrivia, "eslintfoo", false},
		{"block eslint bare", ast.KindMultiLineCommentTrivia, "eslint", false},
		{"block eslint tab", ast.KindMultiLineCommentTrivia, "eslint\tfoo", false},
		{"block globalfoo", ast.KindMultiLineCommentTrivia, "globalfoo", false},
		{"block global bare", ast.KindMultiLineCommentTrivia, "global", false},
		{"block globalsfoo", ast.KindMultiLineCommentTrivia, "globalsfoo", false},
		{"block globals bare", ast.KindMultiLineCommentTrivia, "globals", false},
		{"block exportedfoo", ast.KindMultiLineCommentTrivia, "exportedfoo", false},
		{"block exported bare", ast.KindMultiLineCommentTrivia, "exported", false},
		{"block leading space eslint", ast.KindMultiLineCommentTrivia, " eslint", false},
		{"block leading space eslint-disable", ast.KindMultiLineCommentTrivia, " eslint-disable", false},
		{"block leading space global", ast.KindMultiLineCommentTrivia, " global foo", false},
		{"block uppercase ESLINT", ast.KindMultiLineCommentTrivia, "ESLINT foo", false},
		{"block rslint space", ast.KindMultiLineCommentTrivia, "rslint foo", false},
		{"block empty", ast.KindMultiLineCommentTrivia, "", false},

		// Single-line comment cases
		{"line eslint-disable-next-line", ast.KindSingleLineCommentTrivia, "eslint-disable-next-line", true},
		{"line rslint-disable-next-line", ast.KindSingleLineCommentTrivia, "rslint-disable-next-line", true},
		{"line eslint space is not directive", ast.KindSingleLineCommentTrivia, "eslint foo", false},
		{"line global space is not directive", ast.KindSingleLineCommentTrivia, "global foo", false},
		{"line globals space is not directive", ast.KindSingleLineCommentTrivia, "globals foo", false},
		{"line exported space is not directive", ast.KindSingleLineCommentTrivia, "exported foo", false},
		{"line eslintfoo", ast.KindSingleLineCommentTrivia, "eslintfoo", false},
		{"line leading space", ast.KindSingleLineCommentTrivia, " eslint-disable-next-line", false},

		// Non-comment kind
		{"unknown kind", ast.KindUnknown, "eslint-disable", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsDirectiveComment(tt.kind, tt.trimmedValue); got != tt.want {
				t.Errorf("IsDirectiveComment(%v, %q) = %v, want %v", tt.kind, tt.trimmedValue, got, tt.want)
			}
		})
	}
}
