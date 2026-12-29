package estree_test

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/api/encoder"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/languages/js/estree"
)

func TestBuildWithOriginsAndProjectOriginsParity(t *testing.T) {
	sourceText := `
		export function f() {
			void import.meta;
			const t = new.target;
			const chain = (a as any)?.b?.c;
			const seq = (1, 2, 3);
			return [t, chain, seq];
		}
	`
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test/origins.ts",
		PathKey:  tspath.PathKey("/test/origins.ts"),
	}, sourceText, core.ScriptKindTS)
	table := encoder.GetNodeIndexTable(file)
	opts := estree.Options{SourceType: "module"}

	var builder estree.Builder
	frame, withOrigins, err := builder.BuildWithOrigins(t.Context(), file, opts, table)
	if err != nil {
		t.Fatal(err)
	}
	if len(frame) == 0 {
		t.Fatal("expected non-empty ESTree frame")
	}
	builder.Reset()

	projectedOnly, err := builder.ProjectOrigins(t.Context(), file, opts, table)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(withOrigins, projectedOnly) {
		t.Fatalf("ProjectOrigins diverged from BuildWithOrigins:\nwithOrigins=%+v\nprojectedOnly=%+v", withOrigins, projectedOnly)
	}
	if len(withOrigins.FirstTokens) < 2 {
		t.Fatalf("expected MetaProperty firstTokens for import.meta and new.target, got %+v", withOrigins.FirstTokens)
	}
	if len(withOrigins.Aliases) == 0 {
		t.Fatalf("expected SequenceExpression aliases for (1, 2, 3)")
	}
	if len(withOrigins.ChainAliases) == 0 {
		t.Fatalf("expected ChainExpression aliases for optional chain")
	}
}

func TestBuildWithOriginsAndProjectOriginsParityJSWithTSESTree(t *testing.T) {
	cases := []struct {
		name         string
		fileName     string
		scriptKind   core.ScriptKind
		sourceType   string
		sourceText   string
		expectChains bool
		expectMeta   bool
		expectAlias  bool
	}{
		{
			name:       "module js with params, classes, JSDoc and chains",
			fileName:   "/test/typed.js",
			scriptKind: core.ScriptKindJS,
			sourceType: "module",
			// No leading trivia so TSESTree vs Espree bytes differ strictly on TSESTree fields/tokens.
			sourceText: `export const identity = (value, { a } = {}, [b] = [], ...rest) => [value, a, b, rest];
export const Example = class {
	field = 1;
	accessor prop = 2;
	method(arg) {
		void import.meta;
		const t = new.target;
		const chain = arg?.b?.c;
		return (arg, this.field, t, chain);
	}
};
/** @implements {Foo} */
/** @extends {Base<>} */
export class Doc extends Base {
	/** @private */
	constructor(x) {
		super(x);
		this.x = x;
	}
}
/** @extends {Base<} */
export class MalformedJSDocExtends extends Base {}
const kw = { static: 1, let: 2, yield: 3 };
`,
			expectChains: true,
			expectMeta:   true,
			expectAlias:  true,
		},
		{
			name:       "commonjs cjs",
			fileName:   "/test/common.cjs",
			scriptKind: core.ScriptKindJS,
			sourceType: "commonjs",
			sourceText: `const identity = (value) => value;
module.exports = { identity };
`,
		},
		{
			name:       "jsx with fragments, namespaced tags, this tag and entities",
			fileName:   "/test/component.jsx",
			scriptKind: core.ScriptKindJSX,
			sourceType: "module",
			sourceText: "export const App = (props) => <><ns:tag a:b=\"1\">a&amp;b\r\nc</ns:tag><this /></>;\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: tspath.RootedFilePath(tc.fileName),
				PathKey:  tspath.PathKey(tc.fileName),
			}, tc.sourceText, tc.scriptKind)
			table := encoder.GetNodeIndexTable(file)
			tsOpts := estree.Options{SourceType: tc.sourceType, TSESTree: true}
			jsOpts := estree.Options{SourceType: tc.sourceType}

			var builder estree.Builder
			tsFrame, withOrigins, err := builder.BuildWithOrigins(t.Context(), file, tsOpts, table)
			if err != nil {
				t.Fatal(err)
			}
			builder.Reset()
			jsFrame, err := builder.Build(t.Context(), file, jsOpts)
			if err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(tsFrame, jsFrame) {
				t.Fatal("TSESTree=true on JS/JSX should emit TSESTree fields/tokens rather than Espree output")
			}
			builder.Reset()

			projectedOnly, err := builder.ProjectOrigins(t.Context(), file, tsOpts, table)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(withOrigins, projectedOnly) {
				t.Fatalf("ProjectOrigins diverged from BuildWithOrigins for TSESTree JS:\nwithOrigins=%+v\nprojectedOnly=%+v", withOrigins, projectedOnly)
			}
			if tc.expectMeta && len(withOrigins.FirstTokens) < 2 {
				t.Fatalf("expected MetaProperty firstTokens, got %+v", withOrigins.FirstTokens)
			}
			if tc.expectAlias && len(withOrigins.Aliases) == 0 {
				t.Fatalf("expected SequenceExpression aliases in TSESTree JS projection")
			}
			if tc.expectChains && len(withOrigins.ChainAliases) == 0 {
				t.Fatalf("expected ChainExpression aliases in TSESTree JS projection")
			}
		})
	}
}

func TestProjectOriginsParityNonASCIIAndInvalidUTF8Source(t *testing.T) {
	// Include 2-byte UTF-8, 3-byte CJK, 4-byte surrogate-pair emoji, and CRLF
	// BEFORE and INSIDE SequenceExpression, ChainExpression, import.meta, new.target.
	sourceText := "// café 中文 😀\r\n" +
		"export function f(a: any) {\r\n" +
		"\tconst label = \"😀中文é\";\r\n" +
		"\tvoid import.meta;\r\n" +
		"\tconst t = new.target;\r\n" +
		"\tconst chain = (a as any)?.b?.[\"😀\"]?.c;\r\n" +
		"\tconst seq = (\"😀\", \"中\", 3, 4);\r\n" +
		"\treturn [label, t, chain, seq];\r\n" +
		"}\r\n"
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test/non_ascii_origins.ts",
		PathKey:  tspath.PathKey("/test/non_ascii_origins.ts"),
	}, sourceText, core.ScriptKindTS)
	table := encoder.GetNodeIndexTable(file)
	opts := estree.Options{SourceType: "module"}

	var builder estree.Builder
	frame, withOrigins, err := builder.BuildWithOrigins(t.Context(), file, opts, table)
	if err != nil {
		t.Fatal(err)
	}
	if len(frame) == 0 {
		t.Fatal("expected non-empty ESTree frame")
	}
	builder.Reset()

	projectedOnly, err := builder.ProjectOrigins(t.Context(), file, opts, table)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(withOrigins, projectedOnly) {
		t.Fatalf("non-ASCII ProjectOrigins diverged from BuildWithOrigins:\nwithOrigins  =%+v\nprojectedOnly=%+v", withOrigins, projectedOnly)
	}
	if len(projectedOnly.Aliases) == 0 || len(projectedOnly.ChainAliases) == 0 {
		t.Fatalf("expected non-empty Aliases and ChainAliases, got aliases=%d chains=%d", len(projectedOnly.Aliases), len(projectedOnly.ChainAliases))
	}

	// Verify pure-ASCII vs invalid UTF-8 byte (0xFF) both project cleanly without
	// skipping UTF-8 validation on invalid source slices.
	invalidUTF8Src := "export const s = \"abc" + "\xff" + "def\";\n"
	invalidFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test/invalid_utf8.ts",
		PathKey:  tspath.PathKey("/test/invalid_utf8.ts"),
	}, invalidUTF8Src, core.ScriptKindTS)
	invalidTable := encoder.GetNodeIndexTable(invalidFile)
	builder.Reset()
	invalidFrame, invalidWithOrigins, err := builder.BuildWithOrigins(t.Context(), invalidFile, opts, invalidTable)
	if err != nil {
		t.Fatalf("BuildWithOrigins(invalid UTF-8): %v", err)
	}
	if len(invalidFrame) == 0 {
		t.Fatal("expected non-empty frame for invalid UTF-8 source")
	}
	builder.Reset()
	invalidProjOnly, err := builder.ProjectOrigins(t.Context(), invalidFile, opts, invalidTable)
	if err != nil {
		t.Fatalf("ProjectOrigins(invalid UTF-8): %v", err)
	}
	if !reflect.DeepEqual(invalidWithOrigins, invalidProjOnly) {
		t.Fatalf("invalid UTF-8 ProjectOrigins diverged")
	}
}
