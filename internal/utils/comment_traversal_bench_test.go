package utils

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
)

func BenchmarkForEachComment(b *testing.B) {
	b.Run("no_slash", func(b *testing.B) {
		sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/comments.ts", PathKey: "/comments.ts",
		}, strings.Repeat("let value = 1;\n", 512), core.ScriptKindTS)
		b.ReportAllocs()
		for b.Loop() {
			comments := 0
			ForEachComment(sourceFile.AsNode(), func(*ast.CommentRange) { comments++ }, sourceFile)
			if comments != 0 {
				b.Fatalf("comments = %d, want 0", comments)
			}
		}
	})

	b.Run("subtree_no_slash_in_large_file", func(b *testing.B) {
		source := strings.Repeat("const pad = 1;\n", 1024) +
			"const target = 1 + 2;\n" +
			"// comment at end of file\n"
		sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/subtree.ts", PathKey: "/subtree.ts",
		}, source, core.ScriptKindTS)
		target := sourceFile.Statements.Nodes[1024]
		b.ReportAllocs()
		for b.Loop() {
			comments := 0
			ForEachComment(target, func(*ast.CommentRange) { comments++ }, sourceFile)
			if comments != 0 {
				b.Fatalf("comments = %d, want 0", comments)
			}
		}
	})

	for _, fixture := range []struct {
		name, source string
		comments     int
	}{
		{"statements", strings.Repeat("let value = 1 /* comment */;\n", 512), 512},
		{"wide", "const values = [" + strings.Repeat("0 /* comment */,", 4096) + "];", 4096},
		{"nested", "const value = " + strings.Repeat("(", 512) + "1 /* comment */" + strings.Repeat(")", 512) + ";", 1},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			parse := func() *ast.SourceFile {
				return parser.ParseSourceFile(ast.SourceFileParseOptions{
					FileName: "/comments.ts", PathKey: "/comments.ts",
				}, fixture.source, core.ScriptKindTS)
			}
			for _, warm := range []bool{false, true} {
				name := "cold"
				if warm {
					name = "warm"
				}
				b.Run(name, func(b *testing.B) {
					sourceFile := parse()
					if warm {
						ForEachToken(sourceFile.AsNode(), func(*ast.Node) {}, sourceFile)
					}
					b.ReportAllocs()
					for b.Loop() {
						if !warm {
							// Measure first collection without including parsing, and do
							// not let a previous iteration populate this file's cache.
							b.StopTimer()
							sourceFile = parse()
							b.StartTimer()
						}
						comments := 0
						ForEachComment(sourceFile.AsNode(), func(*ast.CommentRange) { comments++ }, sourceFile)
						if comments != fixture.comments {
							b.Fatalf("comments = %d, want %d", comments, fixture.comments)
						}
					}
				})
			}
		})
	}
}

func BenchmarkGetAndHasCommentsInRange(b *testing.B) {
	noCommentSrc := "const a = 1;\n   \nconst b = 2;\n"
	noCommentSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/nocomment.ts", PathKey: "/nocomment.ts",
	}, noCommentSrc, core.ScriptKindTS)
	noCommentRange := core.NewTextRange(strings.IndexByte(noCommentSrc, ';')+1, strings.LastIndex(noCommentSrc, "const"))

	withCommentSrc := "const a = 1; /* hi */\nconst b = 2;\n"
	withCommentSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/with-comment.ts", PathKey: "/with-comment.ts",
	}, withCommentSrc, core.ScriptKindTS)
	withCommentRange := core.NewTextRange(strings.IndexByte(withCommentSrc, ';')+1, strings.LastIndex(withCommentSrc, "const"))

	b.Run("GetCommentsInRange/no_slash", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			count := 0
			for range GetCommentsInRange(noCommentSF, noCommentRange) {
				count++
			}
			if count != 0 {
				b.Fatalf("count = %d, want 0", count)
			}
		}
	})
	b.Run("GetCommentsInRange/with_comment", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			count := 0
			for range GetCommentsInRange(withCommentSF, withCommentRange) {
				count++
			}
			if count != 1 {
				b.Fatalf("count = %d, want 1", count)
			}
		}
	})
	b.Run("HasCommentsInRange/no_slash", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if HasCommentsInRange(noCommentSF, noCommentRange) {
				b.Fatal("expected false")
			}
		}
	})
	b.Run("HasCommentsInRange/with_comment", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if !HasCommentsInRange(withCommentSF, withCommentRange) {
				b.Fatal("expected true")
			}
		}
	})
}

func BenchmarkHasCommentInsideNode(b *testing.B) {
	noSlashSrc := "const arr = [" + strings.Repeat("1, ", 512) + "0];"
	noSlashSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/noslash.ts", PathKey: "/noslash.ts",
	}, noSlashSrc, core.ScriptKindTS)
	noSlashNode := noSlashSF.Statements.Nodes[0]

	earlyCommentSrc := "const arr = [/* early */ " + strings.Repeat("1, ", 512) + "0];"
	earlyCommentSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/early.ts", PathKey: "/early.ts",
	}, earlyCommentSrc, core.ScriptKindTS)
	earlyCommentNode := earlyCommentSF.Statements.Nodes[0]

	b.Run("no_slash", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if HasCommentInsideNode(noSlashSF, noSlashNode) {
				b.Fatal("expected false")
			}
		}
	})
	b.Run("early_comment_short_circuit", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if !HasCommentInsideNode(earlyCommentSF, earlyCommentNode) {
				b.Fatal("expected true")
			}
		}
	})
}
