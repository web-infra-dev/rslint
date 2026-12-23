package linter

import (
	"context"
	"fmt"
	"runtime"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// typeCheckRequest bundles the inputs for runTypeCheckAcrossPrograms.
type typeCheckRequest struct {
	Programs       []*program.Program
	SingleThreaded bool
	ProjectSources bool
}

// runTypeCheckAcrossPrograms runs program-scoped semantic diagnostics
// against every Program that exposes that capability. The source construction
// strategy remains private; the linter schedules only the capability it needs.
//
// Aggregates diagnostics via collectNoEmitDiagnostics, which mirrors
// compiler.GetDiagnosticsOfAnyProgram(file=nil) but enforces tsc --noEmit
// semantics regardless of whether the user's tsconfig sets noEmit.
// It covers config-parsing, syntactic, program, global, semantic, and
// (when GetEmitDeclarations() is set) declaration diagnostics.
// @ts-ignore / @ts-expect-error suppression and TS2578 unused-directive
// errors are handled inside typescript-go.
//
// Cross-program dedupe: shared declaration files (typical with project
// references and pulled-in node_modules .d.ts) appear in multiple programs.
// Each collected diagnostic freezes its canonical (filePath, code, pos, end,
// final message) key, including message chains and related information, for
// deduplication by the caller.
//
// req.Programs is a private slice transferred by lintExecution. Each slot is
// consumed before dispatch; diagnostics, not Programs, survive the phase.
func runTypeCheckAcrossPrograms(req typeCheckRequest) [][]collectedTypeCheckDiagnostic {
	defer clear(req.Programs)
	collected := make([][]collectedTypeCheckDiagnostic, len(req.Programs))
	var indices []int
	for i, prog := range req.Programs {
		if prog != nil && prog.CanProvideProgramDiagnostics() {
			indices = append(indices, i)
		} else {
			req.Programs[i] = nil
		}
	}
	if !req.SingleThreaded && len(indices) > 1 {
		budget := max(1, runtime.GOMAXPROCS(0))
		limits := effectiveSchedulingLimits(budget)
		estimates := make([]int, len(indices))
		weights := make([]int, len(indices))
		totalShards, totalWeight := 0, 0
		for slot, progIndex := range indices {
			prog := req.Programs[progIndex]
			checkers := programCheckerHint(prog)
			estimates[slot] = checkers
			weights[slot] = estimateProgramMemoryWeight(true, loadedProgramWeightFiles(prog), 0, checkers)
			totalShards += estimates[slot]
			totalWeight += weights[slot]
		}
		if len(indices) > limits.maxPrograms ||
			totalShards > budget ||
			totalWeight > limits.memBudget ||
			(limits.maxActiveCheckers > 0 && totalShards > limits.maxActiveCheckers) {
			admission := newProgramAdmission(budget, limits.maxPrograms, limits.memBudget)
			admission.maxActiveCheckers = limits.maxActiveCheckers
			admission.runWithThinRootsAndCheckers(
				estimates,
				weights,
				estimates,
				nil,
				func(slot int, _ *programReservation) {
					progIndex := indices[slot]
					prog := req.Programs[progIndex]
					req.Programs[progIndex] = nil
					collected[progIndex] = runTypeCheckForProgram(prog, req.ProjectSources)
				},
			)
			return collected
		}
	}
	wg := newLintWorkGroup(req.SingleThreaded)
	for _, progIndex := range indices {
		programIndex := progIndex
		program := req.Programs[programIndex]
		req.Programs[programIndex] = nil
		wg.Queue(func() {
			collected[programIndex] = runTypeCheckForProgram(program, req.ProjectSources)
		})
	}
	wg.RunAndWait()

	// Program diagnostics are computed in parallel above, but survivor choice
	// follows stable Program input order rather than goroutine completion order.
	return collected
}

func emitDeduplicatedTypeCheckDiagnostics(collected [][]collectedTypeCheckDiagnostic, onDiagnostic DiagnosticHandler) {
	seen := make(map[typeCheckDedupeKey]struct{})
	for _, programDiagnostics := range collected {
		for _, diagnostic := range programDiagnostics {
			if _, duplicate := seen[diagnostic.key]; duplicate {
				continue
			}
			seen[diagnostic.key] = struct{}{}
			onDiagnostic(diagnostic.ruleDiagnostic)
		}
	}
}

type collectedTypeCheckDiagnostic struct {
	key            typeCheckDedupeKey
	ruleDiagnostic rule.RuleDiagnostic
}

func runTypeCheckForProgram(prog *program.Program, projectSources bool) []collectedTypeCheckDiagnostic {
	ctx := context.Background()
	diags := prog.NoEmitDiagnostics(ctx)
	collected := make([]collectedTypeCheckDiagnostic, 0, len(diags))

	for _, d := range diags {
		file := d.File()
		// Diagnostics without an attached file have no source location to
		// render against. Examples: TS18003 ("No inputs were found in
		// config file"), TS5108 ("Option ... has been removed"), TS2318
		// ("Cannot find global type") — all surface from
		// GetDiagnosticsOfAnyProgram with d.File()==nil.
		//
		// rslint --type-check intentionally drops these — see
		// "Diagnostics without a source location" in
		// website/docs/en/guide/type-checking.md. The behaviour is
		// pinned by TestBoundary_NoSourceLocationDiagnosticsDropped.
		if file == nil {
			continue
		}

		// Suppression for @ts-ignore / @ts-expect-error / @ts-nocheck and
		// the corresponding TS2578 unused-directive errors is already
		// handled inside typescript-go (GetDiagnosticsOfAnyProgram). We do
		// not add an rslint-specific disable channel here on purpose:
		// type-check is meant to be a transparent passthrough of tsc.

		message := flattenDiagnosticMessage(d)
		diagnostic := newTypeScriptDiagnostic(file, d, message)
		if projectSources {
			diagnostic.SourceFile = diagnosticTextSource(file)
		}
		collected = append(collected, collectedTypeCheckDiagnostic{
			key:            typeCheckDedupeKeyForDiagnostic(prog, d),
			ruleDiagnostic: diagnostic,
		})
	}
	return collected
}

type typeCheckDedupeKey struct {
	path    string
	code    int32
	pos     int
	end     int
	message string
}

func typeCheckDedupeKeyForDiagnostic(prog *program.Program, d *ast.Diagnostic) typeCheckDedupeKey {
	loc := d.Loc()
	return typeCheckDedupeKey{
		path:    typeCheckFilesystemPathID(prog, d.File().FileName().AsString()),
		code:    d.Code(),
		pos:     loc.Pos(),
		end:     loc.End(),
		message: flattenDiagnosticMessageForIdentity(prog, d),
	}
}

func typeCheckFilesystemPathID(prog *program.Program, filePath string) string {
	filePath = tspath.NormalizePath(filePath)
	if prog == nil {
		return filePath
	}
	currentDir, _ := hostfs.RootedDirectoryPath(prog.CurrentDirectory())
	filePath = tspath.GetNormalizedAbsolutePath(filePath, currentDir)
	if realPath := hostfs.VFSRealpath(prog.FS(), filePath); realPath != "" {
		filePath = tspath.NormalizePath(realPath)
	}
	return hostfs.PathKey(filePath, "", tspath.CaseSensitive).AsString()
}

// flattenDiagnosticMessage builds a human-readable message from a
// TypeScript diagnostic, including its MessageChain and
// RelatedInformation. Format mirrors tsc's output.
func flattenDiagnosticMessage(d *ast.Diagnostic) string {
	return flattenDiagnosticMessageWithRelatedPath(d, func(file *ast.SourceFile) string {
		return file.FileName().AsString()
	})
}

func flattenDiagnosticMessageForIdentity(prog *program.Program, d *ast.Diagnostic) string {
	return flattenDiagnosticMessageWithRelatedPath(d, func(file *ast.SourceFile) string {
		return typeCheckFilesystemPathID(prog, file.FileName().AsString())
	})
}

func flattenDiagnosticMessageWithRelatedPath(d *ast.Diagnostic, relatedPath func(*ast.SourceFile) string) string {
	var b strings.Builder
	b.WriteString(d.String())
	for _, chain := range d.MessageChain() {
		flattenMessageChain(&b, chain, 1)
	}
	for _, related := range d.RelatedInformation() {
		if related.File() != nil {
			line, _ := scanner.GetECMALineAndUTF16CharacterOfPosition(related.File(), related.Pos())
			fmt.Fprintf(&b, "\n  %s:%d: %s", relatedPath(related.File()), line+1, related.String())
		}
	}
	return b.String()
}

func flattenMessageChain(b *strings.Builder, chain *ast.Diagnostic, level int) {
	b.WriteByte('\n')
	for range level {
		b.WriteString("  ")
	}
	b.WriteString(chain.String())
	for _, child := range chain.MessageChain() {
		flattenMessageChain(b, child, level+1)
	}
}
