package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	api "github.com/web-infra-dev/rslint/internal/api"
)

func TestHandleGetAstInfoProgramCacheInvalidation(t *testing.T) {
	cache := astInfoProgramCache
	cache.mu.Lock()
	originalFileContent := cache.fileContent
	originalSourceFileName := cache.sourceFileName
	originalCompilerOptions := cache.compilerOptions
	originalProgram := cache.program
	originalSourceFile := cache.sourceFile
	cache.fileContent = ""
	cache.sourceFileName = ""
	cache.compilerOptions = ""
	cache.program = nil
	cache.sourceFile = nil
	cache.mu.Unlock()
	t.Cleanup(func() {
		cache.mu.Lock()
		cache.fileContent = originalFileContent
		cache.sourceFileName = originalSourceFileName
		cache.compilerOptions = originalCompilerOptions
		cache.program = originalProgram
		cache.sourceFile = originalSourceFile
		cache.mu.Unlock()
	})

	handler := &Handler{}
	loadProgram := func(fileName, content string, compilerOptions map[string]any) *compiler.Program {
		t.Helper()
		response, err := handler.HandleGetAstInfo(api.GetAstInfoRequest{
			FileContent:     content,
			SourceFileName:  fileName,
			Kind:            int(ast.KindSourceFile),
			CompilerOptions: compilerOptions,
		})
		if err != nil {
			t.Fatalf("HandleGetAstInfo() error = %v", err)
		}
		if response.Node == nil || response.Node.Kind != int(ast.KindSourceFile) {
			t.Fatalf("HandleGetAstInfo() node = %#v, want SourceFile", response.Node)
		}

		optionsJSON := "{}"
		if compilerOptions != nil {
			encoded, err := json.Marshal(compilerOptions)
			if err != nil {
				t.Fatalf("marshal compiler options: %v", err)
			}
			optionsJSON = string(encoded)
		}
		program, sourceFile := getCachedProgram(fileName, content, optionsJSON)
		if program == nil || sourceFile == nil {
			t.Fatal("HandleGetAstInfo() did not publish its Program cache entry")
		}
		return program
	}

	const initialContent = "const value = 1\n"
	initialProgram := loadProgram("/index.ts", initialContent, nil)
	if cachedProgram := loadProgram("/index.ts", initialContent, nil); cachedProgram != initialProgram {
		t.Fatal("identical content and compiler options did not reuse the cached Program")
	}
	jsxProgram := loadProgram("/index.tsx", initialContent, nil)
	if jsxProgram == initialProgram {
		t.Fatal("changed source filename reused the previous Program")
	}

	const changedContent = "const value = 2\n"
	if cachedProgram, _ := getCachedProgram("/index.tsx", changedContent, "{}"); cachedProgram != nil {
		t.Fatal("changed content unexpectedly matched the cached Program")
	}
	changedContentProgram := loadProgram("/index.tsx", changedContent, nil)
	if changedContentProgram == jsxProgram {
		t.Fatal("changed content reused the previous Program")
	}

	changedOptions := map[string]any{"strict": false}
	changedOptionsJSON, err := json.Marshal(changedOptions)
	if err != nil {
		t.Fatalf("marshal changed compiler options: %v", err)
	}
	if cachedProgram, _ := getCachedProgram("/index.tsx", changedContent, string(changedOptionsJSON)); cachedProgram != nil {
		t.Fatal("changed compiler options unexpectedly matched the cached Program")
	}
	if changedOptionsProgram := loadProgram("/index.tsx", changedContent, changedOptions); changedOptionsProgram == changedContentProgram {
		t.Fatal("changed compiler options reused the previous Program")
	}
}

func TestHandleGetAstInfoUsesRequestedSourceFileName(t *testing.T) {
	handler := &Handler{}
	for _, testCase := range []struct {
		name     string
		fileName string
		content  string
	}{
		{name: "default", content: "const value = 1\n"},
		{name: "JavaScript", fileName: "index.js", content: "const value = 1\n"},
		{name: "TypeScript JSX", fileName: "index.tsx", content: "const value = <div />\n"},
		{name: "JavaScript JSX", fileName: "index.jsx", content: "const value = <div />\n"},
		{name: "dot segment", fileName: "./index.ts", content: "const value = 1\n"},
		{name: "parent segment", fileName: "src/../index.ts", content: "const value = 1\n"},
		{name: "absolute", fileName: "/index.ts", content: "const value = 1\n"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			response, err := handler.HandleGetAstInfo(api.GetAstInfoRequest{
				FileContent:    testCase.content,
				SourceFileName: testCase.fileName,
				Kind:           int(ast.KindSourceFile),
			})
			if err != nil {
				t.Fatalf("HandleGetAstInfo() error = %v", err)
			}
			if response.Node == nil || response.Node.Kind != int(ast.KindSourceFile) {
				t.Fatalf("HandleGetAstInfo() node = %#v, want SourceFile", response.Node)
			}

			wantFileName := testCase.fileName
			if wantFileName == "" {
				wantFileName = "index.ts"
			}
			wantFileName = tspath.ResolvePath("/", wantFileName)
			if astInfoProgramCache.sourceFile == nil || astInfoProgramCache.sourceFile.FileName().AsString() != wantFileName {
				t.Fatalf("source file = %v, want %s", astInfoProgramCache.sourceFile, wantFileName)
			}
		})
	}
}

func TestHandleGetAstInfoNestedGenericExpansion(t *testing.T) {
	const code = "interface Box<T> { value: T }\n" +
		"declare const x: Box<Box<Box<Box<Box<string>>>>>;\n" +
		"declare const deep: Box<Box<Box<Box<Box<Box<Box<Box<Box<Box<string>>>>>>>>>>;\n"

	handler := &Handler{}

	xPos := strings.Index(code, "x:")
	resp, err := handler.HandleGetAstInfo(api.GetAstInfoRequest{
		FileContent: code,
		Position:    xPos,
	})
	if err != nil {
		t.Fatalf("HandleGetAstInfo(x) error = %v", err)
	}
	cur := resp.Type
	for i := range 4 {
		if cur == nil || len(cur.TypeArguments) != 1 {
			t.Fatalf("x TypeArguments[0] missing at hop %d: %+v", i, cur)
		}
		cur = cur.TypeArguments[0]
	}
	if cur.Id == 0 || cur.TypeString != "Box<string>" {
		t.Fatalf("4th nested TypeArgument = %+v, want full Box<string>", cur)
	}
	if len(cur.TypeArguments) != 1 || cur.TypeArguments[0].TypeString != "string" {
		t.Fatalf("Box<string>.TypeArguments = %+v, want [string]", cur.TypeArguments)
	}

	// Even past the recursion depth cap, LazyTypeView must never receive a Pos
	// pointing back to the generic declaration `interface Box<T>`.
	deepPos := strings.Index(code, "deep:")
	deepResp, err := handler.HandleGetAstInfo(api.GetAstInfoRequest{
		FileContent: code,
		Position:    deepPos,
	})
	if err != nil {
		t.Fatalf("HandleGetAstInfo(deep) error = %v", err)
	}
	cur = deepResp.Type
	for cur != nil && cur.Id != 0 && len(cur.TypeArguments) > 0 {
		cur = cur.TypeArguments[0]
	}
	if cur == nil || cur.Id != 0 {
		t.Fatalf("expected depth-capped shallow Box<...> in Box^10<string>, got %+v", cur)
	}
	if cur.Pos != 0 {
		refetch, err := handler.HandleGetAstInfo(api.GetAstInfoRequest{
			FileContent: code,
			Position:    cur.Pos,
			FileName:    cur.FileName,
		})
		if err != nil {
			t.Fatalf("refetch error = %v", err)
		}
		t.Fatalf("truncated %q unexpectedly emitted pos=%d (resolves to %+v)", cur.TypeString, cur.Pos, refetch.Type)
	}
}
