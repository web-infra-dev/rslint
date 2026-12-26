package staticeval

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

func buildBenchmarkSourceFile(b *testing.B, blocks int, typeHeavy bool) *ast.SourceFile {
	b.Helper()
	var sb strings.Builder
	sb.WriteString("import { readFile, writeFile } from 'fs';\n")
	sb.WriteString("export { readFile };\n")
	for i := range blocks {
		if typeHeavy {
			fmt.Fprintf(&sb, "export interface Record%d<T extends string | number = string> {\n", i)
			fmt.Fprintf(&sb, "  readonly id: number;\n  name: T;\n  tags: readonly (string | number)[];\n  nested?: { key: string; value: T | null };\n}\n")
			fmt.Fprintf(&sb, "export type Mapped%d<T> = { [K in keyof T]?: T[K] extends string ? number : boolean };\n", i)
		}
		fmt.Fprintf(&sb, "export class Service%d {\n", i)
		fmt.Fprintf(&sb, "  private items: string[] = ['a', 'b', 'c'];\n")
		fmt.Fprintf(&sb, "  compute(input: string, count: number): string {\n")
		fmt.Fprintf(&sb, "    const prefix = 'item_';\n")
		fmt.Fprintf(&sb, "    let total = count + 1;\n")
		fmt.Fprintf(&sb, "    const config = { key: prefix + input, limit: total };\n")
		fmt.Fprintf(&sb, "    if (total > 10 && input !== '') {\n")
		fmt.Fprintf(&sb, "      total += 2;\n")
		fmt.Fprintf(&sb, "      this.items.push(config.key);\n")
		fmt.Fprintf(&sb, "    }\n")
		fmt.Fprintf(&sb, "    const { key, limit } = config;\n")
		fmt.Fprintf(&sb, "    return key + ':' + String(limit);\n")
		fmt.Fprintf(&sb, "  }\n")
		fmt.Fprintf(&sb, "}\n")
	}
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePathFromAbsolute("/bench.ts"),
		PathKey:  tspath.CaseSensitive.PathKey(tspath.RootedPathFromAbsolute("/bench.ts")),
	}, sb.String(), core.ScriptKindTS)
	binder.BindSourceFile(sf)
	return sf
}

func BenchmarkComputeReferenceFlags(b *testing.B) {
	ordinarySF := buildBenchmarkSourceFile(b, 80, false)
	typeHeavySF := buildBenchmarkSourceFile(b, 80, true)

	b.Run("OrdinaryTSFile", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			e := NewStaticStringEvaluatorWithSourceFile(nil, ordinarySF)
			e.computeReferenceFlags()
		}
	})

	b.Run("CallEscapesTSFile", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			e := NewStaticStringEvaluatorWithCallEscapes(nil, ordinarySF, nil)
			e.computeReferenceFlags()
		}
	})

	b.Run("TypeHeavyTSFile", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			e := NewStaticStringEvaluatorWithSourceFile(nil, typeHeavySF)
			e.computeReferenceFlags()
		}
	})
}
