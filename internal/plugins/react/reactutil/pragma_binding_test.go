package reactutil

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func TestIsDestructuredFromPragmaImportConsistency(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		code   string
		callee string
		pragma string
		want   bool
	}{
		{
			name:   "named import",
			code:   `import { memo } from 'react'; memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "aliased named import",
			code:   `import { memo as m } from 'react'; m(() => null);`,
			callee: "m",
			want:   true,
		},
		{
			name:   "default import",
			code:   `import memo from 'react'; memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "namespace import",
			code:   `import * as memo from 'react'; memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "custom pragma import matches",
			code:   `import { memo } from 'preact'; memo(() => null);`,
			callee: "memo",
			pragma: "Preact",
			want:   true,
		},
		{
			name:   "wrong module import rejected",
			code:   `import { memo } from 'preact'; memo(() => null);`,
			callee: "memo",
			want:   false,
		},
		{
			name:   "bare assignment from pragma identifier",
			code:   `declare const React: any; const memo = React; memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "object destructure from pragma identifier",
			code:   `declare const React: any; const { memo } = React; memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "nested object destructure from pragma identifier",
			code:   `declare const React: any; const { a: { memo } } = React; memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "array destructure from pragma identifier",
			code:   `declare const React: any; const [memo] = React; memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "member dot access matching name",
			code:   `declare const React: any; const memo = React.memo; memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "member dot access with different property name",
			code:   `declare const React: any; const memo = React.other; memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "member bracket access with different property name",
			code:   `declare const React: any; const memo = React['other']; memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "bare require of pragma module",
			code:   `declare function require(id: string): any; const memo = require('react'); memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "destructured require of pragma module",
			code:   `declare function require(id: string): any; const { memo } = require('react'); memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "require member dot access with different property name",
			code:   `declare function require(id: string): any; const memo = require('react').other; memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "require member bracket access",
			code:   `declare function require(id: string): any; const memo = require('react')['other']; memo(() => null);`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "optional chain member access rejected",
			code:   `declare const React: any; const memo = React?.memo; memo(() => null);`,
			callee: "memo",
			want:   false,
		},
		{
			name:   "optional call require rejected",
			code:   `declare const require: any; const memo = require?.('react'); memo(() => null);`,
			callee: "memo",
			want:   false,
		},
		{
			name:   "non-pragma member access rejected",
			code:   `declare const Other: any; const memo = Other.memo; memo(() => null);`,
			callee: "memo",
			want:   false,
		},
		{
			name:   "non-pragma require rejected",
			code:   `declare function require(id: string): any; const memo = require('preact').memo; memo(() => null);`,
			callee: "memo",
			want:   false,
		},
		{
			name:   "function declaration rejected",
			code:   `function memo(_: any) {} memo(() => null);`,
			callee: "memo",
			want:   false,
		},
		{
			name:   "parameter shadows pragma import",
			code:   `import { memo } from 'react'; function f(memo: any) { memo(() => null); }`,
			callee: "memo",
			want:   false,
		},
		{
			name:   "inner variable shadows pragma import",
			code:   `import { memo } from 'react'; function f(other: any) { const memo = other; memo(() => null); }`,
			callee: "memo",
			want:   false,
		},
		{
			name:   "redeclaration overwrites pragma binding",
			code:   `declare const React: any; declare const other: any; var memo = React.memo; var memo = other; memo(() => null);`,
			callee: "memo",
			want:   false,
		},
		{
			name:   "parameter default sees outer pragma import before body shadowing",
			code:   `import { memo } from 'react'; declare const other: any; function f(x = memo(() => null)) { const memo = other; return x; }`,
			callee: "memo",
			want:   true,
		},
		{
			name:   "named function expression shadows outer pragma import",
			code:   `import { memo } from 'react'; const f = function memo() { memo(() => null); };`,
			callee: "memo",
			want:   false,
		},
		{
			name:   "block lexical const shadows pragma import",
			code:   `import { memo } from 'react'; declare const other: any; { const memo = other; memo(() => null); }`,
			callee: "memo",
			want:   false,
		},
		{
			name:   "outer call after shadowed block still sees pragma import",
			code:   `import { memo } from 'react'; declare const other: any; { const memo = other; void memo; } memo(() => null);`,
			callee: "memo",
			want:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf, typeChecker, done := createTypedProgram(t, map[string]string{"file.tsx": tc.code}, "file.tsx")
			defer done()

			var ident *ast.Node
			utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
				if node.Kind == ast.KindCallExpression {
					callee := node.AsCallExpression().Expression
					if callee != nil && callee.Kind == ast.KindIdentifier && callee.AsIdentifier().Text == tc.callee {
						ident = callee
						return false
					}
				}
				return true
			})
			if ident == nil {
				t.Fatalf("callee identifier %q not found in %q", tc.callee, tc.code)
			}

			ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache())
			scopes := scopeAnalysis.For(ctx)

			for _, mode := range []struct {
				name string
				tc   *checker.Checker
			}{
				{name: "typed", tc: typeChecker},
				{name: "source-only", tc: nil},
			} {
				if got := IsDestructuredFromPragmaImport(ident, tc.pragma, mode.tc, scopes); got != tc.want {
					t.Fatalf("[%s] IsDestructuredFromPragmaImport(%q) = %v, want %v", mode.name, tc.code, got, tc.want)
				}
			}
		})
	}
}

func TestSourceOnlyPragmaBindingReusesDeclarationsScope(t *testing.T) {
	t.Parallel()
	code := `
		import { memo, forwardRef, createElement } from 'react';
		memo(() => null);
		forwardRef(() => null);
		createElement('div');
	`
	sf, _, done := createTypedProgram(t, map[string]string{"file.tsx": code}, "file.tsx")
	defer done()

	ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache())
	scopes := scopeAnalysis.For(ctx)
	before := scopes.Declarations()

	var callees []*ast.Node
	utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
		if node.Kind == ast.KindCallExpression {
			if callee := node.AsCallExpression().Expression; callee != nil && callee.Kind == ast.KindIdentifier {
				callees = append(callees, callee)
			}
		}
		return true
	})
	if len(callees) != 3 {
		t.Fatalf("expected 3 callees, got %d", len(callees))
	}
	for _, callee := range callees {
		if !IsDestructuredFromPragmaImport(callee, "React", nil, scopes) {
			t.Fatalf("expected %q to resolve as pragma import", callee.AsIdentifier().Text)
		}
	}
	if after := scopes.Declarations(); after != before {
		t.Fatal("expected sourceOnlyPragmaBinding to reuse the cached Declarations scope graph")
	}
}
