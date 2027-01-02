package engine

import (
	"context"
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// NewTypeScriptDiagnostic projects a single tsgo diagnostic into rslint's
// shared diagnostic model.
func NewTypeScriptDiagnostic(sourceFile *ast.SourceFile, diagnostic *ast.Diagnostic, description string) rule.RuleDiagnostic {
	return rule.RuleDiagnostic{
		RuleName:     fmt.Sprintf("TypeScript(TS%d)", diagnostic.Code()),
		SourceFile:   sourceFile,
		FilePath:     sourceFile.FileName().AsString(),
		Range:        diagnostic.Loc(),
		Message:      rule.RuleMessage{Description: description},
		Severity:     rule.SeverityError,
		Origin:       rule.DiagnosticOriginTypeScript,
		PreFormatted: true,
	}
}

// collectFileSyntacticDiagnostics projects tsgo syntax diagnostics for one
// source file into rslint's shared diagnostic model.
func collectFileSyntacticDiagnostics(
	ctx context.Context,
	sourceProgram *program.Program,
	sourceFile *ast.SourceFile,
) []rule.RuleDiagnostic {
	if sourceProgram == nil || sourceFile == nil {
		return nil
	}

	typeScriptDiagnostics := sourceProgram.SyntacticDiagnostics(ctx, sourceFile)
	diagnostics := make([]rule.RuleDiagnostic, 0, len(typeScriptDiagnostics))
	for _, diagnostic := range typeScriptDiagnostics {
		diagnostics = append(diagnostics, NewTypeScriptDiagnostic(sourceFile, diagnostic, diagnostic.String()))
	}
	return diagnostics
}
