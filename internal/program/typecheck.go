package program

import (
	"context"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/diagnostics"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

// collectNoEmitDiagnostics mirrors compiler.GetDiagnosticsOfAnyProgram while
// enforcing tsc --noEmit semantics. It stays behind Program's private type
// adapter so linter and rules never unwrap a backend.
//
// Calling GetDiagnosticsOfAnyProgram directly is not equivalent. tsc injects
// NoEmit at its command-line layer, before compiler-option diagnostics are
// cached; rslint receives the user's original tsconfig. Invisible noEmit-gated
// option errors can therefore enter ProgramDiagnostics and short-circuit the
// semantic work even though rslint later drops those diagnostics. This helper
// removes diagnostics that cannot survive rslint's output boundary before the
// short-circuit, filters semantic diagnostics under an explicit NoEmit clone,
// and retains declaration diagnostics under the same policy.
func collectNoEmitDiagnostics(ctx context.Context, b *compilerBackend, maxWorkers ...int) []*ast.Diagnostic {
	if ctx == nil {
		ctx = context.Background()
	}
	limit := 0
	if len(maxWorkers) > 0 {
		limit = maxWorkers[0]
	}
	raw := b.raw
	noEmitOptions := raw.Options().Clone()
	noEmitOptions.NoEmit = core.TSTrue
	configFilePath := raw.Options().ConfigFilePath

	keep := func(diagnostics []*ast.Diagnostic) []*ast.Diagnostic {
		return filterShortCircuitDiagnostics(diagnostics, configFilePath)
	}

	configDiagnostics := keep(raw.GetConfigFileParsingDiagnostics())
	baseline := len(configDiagnostics)
	all := append([]*ast.Diagnostic(nil), configDiagnostics...)
	all = append(all, keep(raw.GetSyntacticDiagnostics(ctx, nil))...)
	all = append(all, filterProgramDiagnostics(raw, raw.GetProgramDiagnostics(), configFilePath)...)
	if len(all) != baseline {
		return all
	}

	raw.GetBindDiagnostics(ctx, nil)
	if raw.Options().ListFilesOnly.IsTrue() {
		return all
	}

	if !raw.SingleThreaded() {
		if pool, ok := raw.GetCheckerPool().(*reclaimableCheckerPool); ok {
			pool.PrewarmNoEmitCheckers(ctx, limit)
		}
	}

	all = append(all, b.Diagnostics(ctx, GlobalDiagnostics, nil)...)
	if len(all) == baseline {
		semantic := compiler.FilterNoEmitSemanticDiagnostics(b.diagnosticsWithWorkers(ctx, SemanticDiagnostics, nil, limit), noEmitOptions)
		all = append(all, semantic...)
		all = append(all, b.Diagnostics(ctx, GlobalDiagnostics, nil)...)
	}
	if noEmitOptions.GetEmitDeclarations() && len(all) == baseline {
		all = append(all, b.diagnosticsWithWorkers(ctx, DeclarationDiagnostics, nil, limit)...)
	}
	return all
}

func filterShortCircuitDiagnostics(diagnostics []*ast.Diagnostic, configFilePath tspath.RootedFilePath) []*ast.Diagnostic {
	filtered := make([]*ast.Diagnostic, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		file := diagnostic.File()
		if file == nil || configFilePath != "" && file.FileName() == configFilePath {
			continue
		}
		filtered = append(filtered, diagnostic)
	}
	return filtered
}

// filterProgramDiagnostics preserves filterShortCircuitDiagnostics's policy for
// ordinary tsconfig option errors, while retaining unavailable content-mapper
// diagnostics (TS18068) emitted when the compiler substituted an empty stub for
// a content-mapped file. Without surfacing TS18068, side-effect and root
// content-mapped files would silently pass type checking.
func filterProgramDiagnostics(
	raw *compiler.Program,
	programDiagnostics []*ast.Diagnostic,
	configFilePath tspath.RootedFilePath,
) []*ast.Diagnostic {
	filtered := make([]*ast.Diagnostic, 0, len(programDiagnostics))
	unavailableCode := diagnostics.Content_mappers_require_the_runExternalCode_command_line_flag_to_be_enabled.Code()
	for _, diagnostic := range programDiagnostics {
		if diagnostic.Code() == unavailableCode {
			if diagnostic.File() != nil {
				filtered = append(filtered, diagnostic)
				continue
			}
			if anchors := contentMapperUnavailableAnchors(raw); len(anchors) > 0 {
				for _, anchor := range anchors {
					filtered = append(filtered, ast.NewDiagnostic(
						anchor,
						core.NewTextRange(0, 0),
						diagnostics.Content_mappers_require_the_runExternalCode_command_line_flag_to_be_enabled,
					))
				}
				continue
			}
		}
		file := diagnostic.File()
		if file == nil || configFilePath != "" && file.FileName() == configFilePath {
			continue
		}
		filtered = append(filtered, diagnostic)
	}
	return filtered
}

// contentMapperUnavailableAnchors resolves fileless TS18068 diagnostics (which
// tsgo emits when contentMappers is inherited via "extends") back to each
// distinct project config whose stubbed content-mapped files triggered the
// fileless diagnostic, so referenced projects are never mis-attributed to the
// root tsconfig.
func contentMapperUnavailableAnchors(raw *compiler.Program) []*ast.SourceFile {
	if raw == nil {
		return nil
	}
	var anchors []*ast.SourceFile
	seen := make(map[*ast.SourceFile]struct{})
	add := func(sf *ast.SourceFile) {
		if sf == nil {
			return
		}
		if _, dup := seen[sf]; dup {
			return
		}
		seen[sf] = struct{}{}
		anchors = append(anchors, sf)
	}
	for _, sf := range raw.SourceFiles() {
		if sf == nil || !sf.IsContentMapperFailureStub() {
			continue
		}
		mapper := raw.GetContentMapper(sf)
		if mapper == nil {
			continue
		}
		config := raw.GetRedirectForResolution(sf)
		if config == nil {
			config = raw.CommandLine()
		}
		if file, _ := tsoptions.GetContentMapperDiagnosticLocation(config, mapper); file != nil {
			// This project's own tsconfig already has a located TS18068.
			continue
		}
		if config != nil && config.ConfigFile != nil && config.ConfigFile.SourceFile != nil {
			add(config.ConfigFile.SourceFile)
		} else {
			add(sf)
		}
	}
	if len(anchors) > 0 {
		return anchors
	}
	if cmd := raw.CommandLine(); cmd != nil && cmd.ConfigFile != nil && cmd.ConfigFile.SourceFile != nil {
		return []*ast.SourceFile{cmd.ConfigFile.SourceFile}
	}
	return nil
}
