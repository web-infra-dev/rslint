package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/fxamacker/cbor/v2"
	"github.com/microsoft/TypeScript/tsc/shim/api/encoder"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type EncodedSourceFile = []byte
type CheckResult = struct {
	ModuleList      []string            `json:"module_list"`
	SourceFiles     []EncodedSourceFile `json:"source_files"`
	RootFiles       []string            `json:"root_files"`
	ModuleExports   [][]SymbolId        `json:"module_exports"`
	Semantic        Semantic            `json:"semantic"`
	Diagnostics     []Diagnostics       `json:"diagnostics"`
	SourceFileExtra []SourceFileExtra   `json:"source_file_extra"`
}
type SourceFileExtra = struct {
	HasExternalModuleIndicator bool `json:"has_external_module_indicator"`
	HasCommonJSModuleIndicator bool `json:"has_common_js_module_indicator"`
}
type Location = struct {
	Start int32 `json:"start"`
	End   int32 `json:"end"`
}
type Diagnostics = struct {
	Message  string    `json:"message"`
	Category int32     `json:"category"`
	File     *int32    `json:"file"`
	Loc      *Location `json:"loc"`
}

func CreateProgram(config string) (*compiler.Program, error) {
	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	currentDirectory, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	currentDirectory = tspath.NormalizePath(currentDirectory)
	host := hostfs.CreateCompilerHost(currentDirectory, fs)
	program, err := hostfs.CreateProgramUsingProjectReferenceSources(
		true,
		fs,
		currentDirectory,
		config,
		host)
	if err != nil {
		return nil, err
	}
	return program, nil
}

func main() {
	os.Exit(runMain())
}

func getDiagnostics(diagnostics []*ast.Diagnostic, fileMap map[string]int32) []Diagnostics {
	diags := []Diagnostics{}
	for _, diag := range diagnostics {
		d := Diagnostics{
			Message:  diag.String(),
			Category: int32(diag.Category()),
		}
		if file := diag.File(); file != nil {
			if fileID, ok := fileMap[file.FileName().AsString()]; ok {
				d.File = &fileID
				if diag.Pos() >= 0 && diag.End() >= 0 {
					// Match the UTF-16 positions used by encoded AST nodes and semantic data.
					positionMap := file.GetPositionMap()
					loc := Location{
						Start: int32(positionMap.UTF8ToUTF16(diag.Pos())),
						End:   int32(positionMap.UTF8ToUTF16(diag.End())),
					}
					d.Loc = &loc
				}
			}
		}
		diags = append(diags, d)
	}
	return diags
}

func printDiagnostics(diagnostics []*ast.Diagnostic) {
	if len(diagnostics) == 0 {
		log.Println("✓ No diagnostics found.")
		return
	}

	// Count by category
	var warnings, errors, suggestions, messages int
	for _, diag := range diagnostics {
		switch int32(diag.Category()) {
		case 0:
			warnings++
		case 1:
			errors++
		case 2:
			suggestions++
		case 3:
			messages++
		}
	}

	log.Printf("\n Found %d diagnostic(s): %d error(s), %d warning(s), %d suggestion(s), %d message(s)\n",
		len(diagnostics), errors, warnings, suggestions, messages)
	log.Println(strings.Repeat("─", 80))

	for i, diag := range diagnostics {
		var category, icon string
		switch int32(diag.Category()) {
		case 0:
			category = "Warning"
			icon = "⚠"
		case 1:
			category = "Error"
			icon = "✗"
		case 2:
			category = "Suggestion"
			icon = "💡"
		case 3:
			category = "Message"
			icon = "ℹ"
		default:
			category = "Unknown"
			icon = "•"
		}

		log.Printf("\n %s %s\n", icon, category)
		log.Printf("   %s\n", diag.String())
		if file := diag.File(); file != nil {
			if diag.Pos() >= 0 && diag.End() >= 0 {
				positionMap := file.GetPositionMap()
				start := positionMap.UTF8ToUTF16(diag.Pos())
				end := positionMap.UTF8ToUTF16(diag.End())
				log.Printf("   → %s:%d-%d\n", file.FileName().AsString(), start, end)
			} else {
				log.Printf("   → %s\n", file.FileName().AsString())
			}
		}

		if i < len(diagnostics)-1 {
			log.Println(strings.Repeat("─", 80))
		}
	}
	log.Println()
}
func runMain() int {
	return run(os.Args[1:], os.Stdout, os.Stderr)
}

func run(args []string, stdout, stderr io.Writer) int {
	usage := func() {
		fmt.Fprintln(stderr, "Usage: tsgo <project|config> [options]")
		fmt.Fprintln(stderr, "  project  Load AST, types, symbols, and diagnostics (--api emits CBOR)")
		fmt.Fprintln(stderr, "  config   Resolve final compiler options as JSON without type checking")
	}
	if len(args) == 0 {
		usage()
		return 0
	}
	switch args[0] {
	case "project":
		return runProject(args[1:], stdout, stderr)
	case "config":
		return runConfig(args[1:], stdout, stderr)
	case "--help", "-help", "-h":
		usage()
		return 0
	default:
		// Flag-only invocations remain compatible with existing tsgo clients.
		if strings.HasPrefix(args[0], "-") {
			return runProject(args, stdout, stderr)
		}
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		usage()
		return 2
	}
}

func runProject(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("project", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var config string
	var apiMode bool
	flags.StringVar(&config, "config", "tsconfig.json", "path to tsconfig.json, relative to the working directory")
	flags.BoolVar(&apiMode, "api", false, "emit project information as CBOR")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: tsgo project [options]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "unexpected positional arguments:", strings.Join(flags.Args(), " "))
		return 2
	}

	program, err := CreateProgram(config)
	if err != nil {
		log.Printf("error creating program: %v", err)
		return 1
	}
	diagnostics := compiler.GetDiagnosticsOfAnyProgram(context.Background(), program, nil, false, func(ctx context.Context, file *ast.SourceFile) []*ast.Diagnostic {

		diags := program.GetBindDiagnostics(ctx, file)
		return diags
	},
		func(ctx context.Context, file *ast.SourceFile) []*ast.Diagnostic {
			diags := program.GetSemanticDiagnostics(ctx, file)
			return diags
		})
	tc, done := program.GetTypeChecker(context.Background())

	defer done()

	checkResult := CheckResult{}
	for _, fileName := range program.CommandLine().FileNames() {
		checkResult.RootFiles = append(checkResult.RootFiles, fileName.AsString())
	}
	checkResult.Semantic = NewSemantic()
	checkResult.SourceFileExtra = []SourceFileExtra{}

	initPrimitiveTypes(tc, &checkResult.Semantic)
	collectExternalSymbols(program, tc, &checkResult.Semantic)
	fileMap := make(map[string]int32)
	sourceFiles := program.GetSourceFiles()
	sourceFileIds := make(map[*ast.SourceFile]SourceFileId, len(sourceFiles))
	for sourcefileId, file := range sourceFiles {
		sourceFileIds[file] = sourcefileId
	}
	for sourcefileId, file := range sourceFiles {
		fileName := file.FileName().AsString()
		fileMap[fileName] = int32(sourcefileId)
		checkResult.ModuleList = append(checkResult.ModuleList, fileName)
		sourceFile := file.AsSourceFile()
		if !sourceFile.IsDeclarationFile && program.IsSourceFromProjectReference(sourceFile.PathKey()) {
			checkResult.RootFiles = append(checkResult.RootFiles, sourceFile.FileName().AsString())
		}

		encodedSourceFile, _, err := encoder.EncodeSourceFile(sourceFile)
		if err != nil {
			log.Printf("error encoding source file %v: %v", file.PathKey(), err)
			return 1
		}
		checkResult.SourceFileExtra = append(checkResult.SourceFileExtra, SourceFileExtra{
			HasExternalModuleIndicator: sourceFile.ExternalModuleIndicator != nil,
			HasCommonJSModuleIndicator: sourceFile.CommonJSModuleIndicator != nil,
		})
		checkResult.SourceFiles = append(checkResult.SourceFiles, encodedSourceFile)

		CollectSemanticInFile(program, tc, file, &checkResult.Semantic, sourcefileId, sourceFileIds)
		exports := []SymbolId{}
		if sourceFile.Symbol != nil {
			for _, symbol := range tc.GetExportsOfModule(sourceFile.Symbol) {
				if symbol.Flags()&ast.SymbolFlagsAlias != 0 {
					if tc.GetTypeOnlyAliasDeclaration(symbol) != nil {
						continue
					}
					if target, ok := tc.ResolveAlias(symbol); ok {
						symbol = target
					}
				}
				if symbol.Flags()&ast.SymbolFlagsValue == 0 {
					continue
				}
				exports = append(exports, checkResult.Semantic.symbolID(symbol))
			}
		}
		checkResult.ModuleExports = append(checkResult.ModuleExports, exports)
	}
	checkResult.Diagnostics = getDiagnostics(diagnostics, fileMap)

	if !apiMode {
		// Print diagnostics in human-readable format
		printDiagnostics(diagnostics)
		if len(diagnostics) > 0 {
			return 1
		}
		return 0
	}

	result, err := cbor.Marshal(checkResult)
	if err != nil {
		log.Printf("error marshaling checkResult: %v", err)
		return 1
	}
	_, err = stdout.Write(result)
	if err != nil {
		log.Printf("error writing result to stdout: %v", err)
		return 1
	}
	return 0
}
