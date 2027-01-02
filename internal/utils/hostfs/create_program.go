package hostfs

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

// SyntacticError carries structured diagnostics for syntax errors.
// Callers can type-assert to access the raw diagnostics for rich rendering.
type SyntacticError struct {
	Diagnostics []*ast.Diagnostic
	msg         string
}

func (e *SyntacticError) Error() string {
	return e.msg
}

type cwdCompilerHost struct {
	compiler.CompilerHost
	currentDirectory tspath.RootedDirectoryPath
}

func (h *cwdCompilerHost) GetCurrentDirectory() tspath.RootedDirectoryPath {
	return h.currentDirectory
}

func HostCurrentDirectory(host compiler.CompilerHost) tspath.RootedDirectoryPath {
	if h, ok := host.(interface {
		GetCurrentDirectory() tspath.RootedDirectoryPath
	}); ok {
		if dir := h.GetCurrentDirectory(); dir != "" {
			return dir
		}
	}
	return tspath.RootedDirectoryPathFromNormalized("/")
}

func WithCurrentDirectory(host compiler.CompilerHost, cwd string) compiler.CompilerHost {
	if host == nil || cwd == "" {
		return host
	}
	if dir, ok := tspath.TryRootedPathFromAbsolute(cwd); ok {
		return &cwdCompilerHost{
			CompilerHost:     host,
			currentDirectory: tspath.RootedDirectoryPathFromPath(dir),
		}
	}
	return host
}

func toRootedFilePaths(fileNames []string, cwd tspath.RootedDirectoryPath) []tspath.RootedFilePath {
	result := make([]tspath.RootedFilePath, len(fileNames))
	for i, name := range fileNames {
		result[i] = tspath.ToRootedFilePath(name, cwd)
	}
	return result
}

func CreateCompilerHost(cwd string, fs vfs.FS) compiler.CompilerHost {
	defaultLibraryPath := bundled.LibPath()
	base := compiler.NewCompilerHost(fs, defaultLibraryPath, nil, nil, nil)
	if cwd != "" {
		if dir, ok := tspath.TryRootedPathFromAbsolute(cwd); ok {
			return &cwdCompilerHost{
				CompilerHost:     base,
				currentDirectory: tspath.RootedDirectoryPathFromPath(dir),
			}
		}
	}
	return base
}

func configNotFoundError(resolvedConfigPath string) error {
	return fmt.Errorf("couldn't read tsconfig at %v", resolvedConfigPath)
}

func CreateProgram(singleThreaded bool, fs vfs.FS, cwd string, tsconfigPath string, host compiler.CompilerHost) (*compiler.Program, error) {
	return createProgram(singleThreaded, fs, cwd, tsconfigPath, host, false, compiler.ProgramFactories{})
}

// CreateProgramWithFactories creates a Program like CreateProgram with optional
// compiler factories (such as a custom ModuleResolver or CheckerPool).
func CreateProgramWithFactories(singleThreaded bool, fs vfs.FS, cwd string, tsconfigPath string, host compiler.CompilerHost, factories compiler.ProgramFactories) (*compiler.Program, error) {
	return createProgram(singleThreaded, fs, cwd, tsconfigPath, host, false, factories)
}

// CreateProgramUsingProjectReferenceSources creates a Program that redirects
// project-reference declaration outputs back to their source files. This is
// the mode used by the TypeScript language service for live source analysis.
func CreateProgramUsingProjectReferenceSources(singleThreaded bool, fs vfs.FS, cwd string, tsconfigPath string, host compiler.CompilerHost) (*compiler.Program, error) {
	return createProgram(singleThreaded, fs, cwd, tsconfigPath, host, true, compiler.ProgramFactories{})
}

func createProgram(singleThreaded bool, fs vfs.FS, cwd string, tsconfigPath string, host compiler.CompilerHost, useSourceOfProjectReference bool, factories compiler.ProgramFactories) (*compiler.Program, error) {
	resolvedConfigPath := tspath.ResolvePath(cwd, tsconfigPath)
	rootedConfigPath, ok := tspath.TryRootedFilePathFromAbsolute(resolvedConfigPath)
	if !ok || !fs.FileExists(rootedConfigPath) {
		return nil, configNotFoundError(resolvedConfigPath)
	}

	configParseResult, _ := tsoptions.GetParsedCommandLineOfConfigFile(rootedConfigPath, &core.CompilerOptions{}, nil, tsoptions.NewDefaultParseConfigHost(fs), nil)

	return createProgramFromConfig(singleThreaded, configParseResult, host, useSourceOfProjectReference, factories)
}

// CreateProgramLenient creates a tsconfig-backed Program but tolerates
// syntactic errors. Callers that own diagnostic admission use this so their
// final target set decides which syntax diagnostics are user-visible.
func CreateProgramLenient(singleThreaded bool, fs vfs.FS, cwd string, tsconfigPath string, host compiler.CompilerHost) (*compiler.Program, error) {
	resolvedConfigPath := tspath.ResolvePath(cwd, tsconfigPath)
	rootedConfigPath, ok := tspath.TryRootedFilePathFromAbsolute(resolvedConfigPath)
	if !ok || !fs.FileExists(rootedConfigPath) {
		return nil, configNotFoundError(resolvedConfigPath)
	}

	configParseResult, _ := tsoptions.GetParsedCommandLineOfConfigFile(rootedConfigPath, &core.CompilerOptions{}, nil, tsoptions.NewDefaultParseConfigHost(fs), nil)

	return createProgramFromParsedConfigLenient(singleThreaded, configParseResult, host, false, compiler.ProgramFactories{})
}

// CreateProgramFromOptions creates a program from in-memory compiler options and root file names,
// without requiring a tsconfig file on disk.
func CreateProgramFromOptions(singleThreaded bool, compilerOptions *core.CompilerOptions, rootFileNames []string, host compiler.CompilerHost) (*compiler.Program, error) {
	cwd := HostCurrentDirectory(host)
	configParseResult := tsoptions.NewParsedCommandLine(
		compilerOptions,
		toRootedFilePaths(rootFileNames, cwd),
		nil,
		cwd,
		host.FS().CaseSensitivity(),
	)

	return createProgramFromConfig(singleThreaded, configParseResult, host, false, compiler.ProgramFactories{})
}

// CreateProgramFromOptionsLenient creates a Program like
// CreateProgramFromOptions but leaves syntax-diagnostic admission to its
// caller.
func CreateProgramFromOptionsLenient(singleThreaded bool, compilerOptions *core.CompilerOptions, rootFileNames []string, host compiler.CompilerHost) (*compiler.Program, error) {
	cwd := HostCurrentDirectory(host)
	configParseResult := tsoptions.NewParsedCommandLine(
		compilerOptions,
		toRootedFilePaths(rootFileNames, cwd),
		nil,
		cwd,
		host.FS().CaseSensitivity(),
	)

	return createProgramFromParsedConfigLenient(singleThreaded, configParseResult, host, false, compiler.ProgramFactories{})
}

func createProgramFromParsedConfigLenient(
	singleThreaded bool,
	config *tsoptions.ParsedCommandLine,
	host compiler.CompilerHost,
	useSourceOfProjectReference bool,
	factories compiler.ProgramFactories,
) (*compiler.Program, error) {
	opts := compiler.ProgramOptions{
		ProgramConfig: compiler.ProgramConfig{
			Config:                      config,
			SingleThreaded:              core.TSTrue,
			UseSourceOfProjectReference: useSourceOfProjectReference,
		},
		ProgramHosts: compiler.ProgramHosts{
			Host: host,
		},
		ProgramFactories: factories,
	}
	if !singleThreaded {
		opts.SingleThreaded = core.TSFalse
	}
	program, err := compiler.NewProgram(context.Background(), opts)
	if err != nil {
		return nil, err
	}
	if program == nil {
		return nil, errors.New("couldn't create program")
	}

	program.BindSourceFiles()
	return program, nil
}

func createProgramFromConfig(singleThreaded bool, config *tsoptions.ParsedCommandLine, host compiler.CompilerHost, useSourceOfProjectReference bool, factories compiler.ProgramFactories) (*compiler.Program, error) {
	opts := compiler.ProgramOptions{
		ProgramConfig: compiler.ProgramConfig{
			Config:                      config,
			SingleThreaded:              core.TSTrue,
			UseSourceOfProjectReference: useSourceOfProjectReference,
		},
		ProgramHosts: compiler.ProgramHosts{
			Host: host,
		},
		ProgramFactories: factories,
	}
	if !singleThreaded {
		opts.SingleThreaded = core.TSFalse
	}
	program, err := compiler.NewProgram(context.Background(), opts)
	if err != nil {
		return nil, err
	}
	if program == nil {
		return nil, errors.New("couldn't create program")
	}

	syntacticDiags := program.GetSyntacticDiagnostics(context.Background(), nil)
	if len(syntacticDiags) != 0 {
		var msgs []string
		for _, d := range syntacticDiags {
			if d.File() != nil {
				line, col := scanner.GetECMALineAndUTF16CharacterOfPosition(d.File(), d.Pos())
				msgs = append(msgs, fmt.Sprintf("  %s(%d,%d): error TS%d: %s",
					d.File().FileName(), line+1, col+1, d.Code(), d.String()))
			} else {
				msgs = append(msgs, fmt.Sprintf("  error TS%d: %s", d.Code(), d.String()))
			}
		}
		return nil, &SyntacticError{
			Diagnostics: syntacticDiags,
			msg:         fmt.Sprintf("found %d syntactic error(s):\n%s", len(syntacticDiags), strings.Join(msgs, "\n")),
		}
	}

	program.BindSourceFiles()

	// program.CreateCheckers()

	return program, nil
}
