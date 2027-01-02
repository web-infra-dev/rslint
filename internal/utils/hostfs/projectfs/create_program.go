package projectfs

import (
	"context"
	"errors"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func toRootedFilePaths(fileNames []string, cwd tspath.RootedDirectoryPath) []tspath.RootedFilePath {
	result := make([]tspath.RootedFilePath, len(fileNames))
	for i, name := range fileNames {
		result[i] = tspath.ToRootedFilePath(name, cwd)
	}
	return result
}

// CreateProgramFromOptionsLenientWithFactories creates a lenient Program from
// in-memory compiler options and root file names with optional compiler
// factories (such as a custom CheckerPool or ModuleResolver).
func CreateProgramFromOptionsLenientWithFactories(
	singleThreaded bool,
	compilerOptions *core.CompilerOptions,
	rootFileNames []string,
	host compiler.CompilerHost,
	factories compiler.ProgramFactories,
) (*compiler.Program, error) {
	cwd := hostfs.HostCurrentDirectory(host)
	configParseResult := tsoptions.NewParsedCommandLine(
		compilerOptions,
		toRootedFilePaths(rootFileNames, cwd),
		nil,
		cwd,
		host.FS().CaseSensitivity(),
	)

	return CreateProgramFromParsedConfigLenientWithFactories(singleThreaded, configParseResult, host, false, factories)
}

// CreateProgramFromParsedConfigLenient creates and binds a Program from an
// already parsed command line while tolerating source syntax errors. Program
// loaders that own config parsing use this to preserve their cache boundary
// without duplicating compiler construction.
func CreateProgramFromParsedConfigLenient(singleThreaded bool, config *tsoptions.ParsedCommandLine, host compiler.CompilerHost) (*compiler.Program, error) {
	return CreateProgramFromParsedConfigLenientWithCheckerPool(singleThreaded, config, host, false, nil)
}

// CreateProgramFromParsedConfigLenientWithProjectReferences enables the source
// redirects used for configured-project discovery while preserving complete
// roots and leaving syntax-diagnostic admission to the caller. Like the
// TypeScript project service, it admits explicitly listed and triple-slash
// referenced JavaScript sources without enabling allowJs for config globs.
func CreateProgramFromParsedConfigLenientWithProjectReferences(singleThreaded bool, config *tsoptions.ParsedCommandLine, host compiler.CompilerHost) (*compiler.Program, error) {
	return CreateProgramFromParsedConfigLenientWithCheckerPool(singleThreaded, config, host, true, nil)
}

// ProjectServiceConfig enables non-TS roots only after the authored extension
// filters have been applied. Keep the original config immutable for explicit
// projects and allow a service plan to retain its own prepared config.
func ProjectServiceConfig(config *tsoptions.ParsedCommandLine) *tsoptions.ParsedCommandLine {
	if config.CompilerOptions().AllowNonTsExtensions.IsTrue() {
		return config
	}
	options := *config.CompilerOptions()
	options.AllowNonTsExtensions = core.TSTrue
	service := config.WithFileNames(config.FileNames())
	service.SetCompilerOptions(&options)
	return service
}

// CreateProgramFromParsedConfigLenientWithCheckerPool creates and binds a
// Program from an already parsed command line with an optional custom
// CheckerPool factory. When useSourceOfProjectReference is true, project
// reference source redirects mirror TypeScript project-service discovery.
func CreateProgramFromParsedConfigLenientWithCheckerPool(
	singleThreaded bool,
	config *tsoptions.ParsedCommandLine,
	host compiler.CompilerHost,
	useSourceOfProjectReference bool,
	createCheckerPool func(*compiler.Program) compiler.CheckerPool,
) (*compiler.Program, error) {
	return CreateProgramFromParsedConfigLenientWithFactories(
		singleThreaded,
		config,
		host,
		useSourceOfProjectReference,
		compiler.ProgramFactories{CreateCheckerPool: createCheckerPool},
	)
}

// CreateProgramFromParsedConfigLenientWithFactories creates and binds a Program
// from an already parsed command line with optional compiler factories. When
// useSourceOfProjectReference is true, project reference source redirects
// mirror TypeScript project-service discovery.
func CreateProgramFromParsedConfigLenientWithFactories(
	singleThreaded bool,
	config *tsoptions.ParsedCommandLine,
	host compiler.CompilerHost,
	useSourceOfProjectReference bool,
	factories compiler.ProgramFactories,
) (*compiler.Program, error) {
	if useSourceOfProjectReference {
		config = ProjectServiceConfig(config)
		var rootPath tspath.PathKey
		if configName := config.ConfigName(); configName != "" {
			rootPath = host.FS().CaseSensitivity().PathKey(configName.AsPath())
		}
		host = &rootProjectReferenceHost{
			CompilerHost: host,
			root:         config,
			rootPath:     rootPath,
		}
	}
	return createProgramFromParsedConfigLenient(singleThreaded, config, host, useSourceOfProjectReference, factories)
}

// ts-go identifies a reference cycle back to the current project by its parsed
// ConfigFile identity. Re-parsing that root would make its own sources look
// like redirected reference sources and suppress their semantic diagnostics.
// Other project reads continue through the caller's metadata/cache host.
type rootProjectReferenceHost struct {
	compiler.CompilerHost
	root     *tsoptions.ParsedCommandLine
	rootPath tspath.PathKey
}

func (host *rootProjectReferenceHost) GetResolvedProjectReference(fileName tspath.RootedFilePath, path tspath.PathKey) *tsoptions.ParsedCommandLine {
	if path == host.rootPath {
		return host.root
	}
	return host.CompilerHost.GetResolvedProjectReference(fileName, path)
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
