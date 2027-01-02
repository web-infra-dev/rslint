package linter

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// typeCheckRequest bundles the inputs for runTypeCheckAcrossPrograms.
type typeCheckRequest struct {
	Ctx                context.Context
	Programs           []*program.Program
	SingleThreaded     bool
	ProjectSources     bool
	CheckCheckerBudget bool
	Reservation        *programReservation
	// RetainsAllPrograms indicates that every prepared Program and its warmed
	// checkers remain retained past the type-check phase (for example, for
	// downstream typed plugins or an owner lease).
	RetainsAllPrograms bool
	// RetainedPrograms, when non-empty, marks individual Programs slice
	// indices that have a downstream consumer (such as Phase-2 native lint
	// under ProgramPhases / --fix --type-check). Programs whose entry is false
	// (such as zero-target projects) release their checker reservation as soon
	// as their type-check finishes.
	RetainedPrograms []bool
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
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	collected := make([][]collectedTypeCheckDiagnostic, len(req.Programs))
	if ctx.Err() != nil {
		return collected
	}
	var indices []int
	for i, prog := range req.Programs {
		if prog != nil && prog.CanProvideProgramDiagnostics() {
			indices = append(indices, i)
		} else {
			req.Programs[i] = nil
		}
	}
	shouldRetain := func(progIndex int) bool {
		return req.RetainsAllPrograms || (progIndex >= 0 && progIndex < len(req.RetainedPrograms) && req.RetainedPrograms[progIndex])
	}
	anyRetained := req.RetainsAllPrograms
	if !anyRetained {
		for _, progIndex := range indices {
			if shouldRetain(progIndex) {
				anyRetained = true
				break
			}
		}
	}
	if req.Reservation != nil {
		if len(indices) == 0 {
			return collected
		}
		if len(indices) == 1 || req.SingleThreaded {
			remainingBySlot := make([]int, len(indices))
			{
				lastSlotByProg := make(map[*program.Program]int, len(indices))
				for slot, progIndex := range indices {
					lastSlotByProg[req.Programs[progIndex]] = slot
				}
				for _, lastSlot := range lastSlotByProg {
					remainingBySlot[lastSlot] = 1
				}
			}
			slot := 0
			for ; slot < len(indices); slot++ {
				if ctx.Err() != nil {
					break
				}
				progIndex := indices[slot]
				prog := req.Programs[progIndex]
				req.Programs[progIndex] = nil
				perChecker, count := program.EstimatedCheckerMemoryBytes(prog)
				cost := cappedMulUint64(count, perChecker, math.MaxUint64)
				if cost > 0 {
					if err := req.Reservation.acquireProgramCheckerMemory(ctx, prog, cost, perChecker); err != nil {
						if !shouldRetain(progIndex) && remainingBySlot[slot] == 1 {
							req.Reservation.releaseProgramCheckerMemory(prog)
						}
						slot++
						break
					}
				}
				tcWorkers := 1
				if req.SingleThreaded {
					req.Reservation.claimShards(1)
				} else {
					tcWorkers = req.Reservation.claimShards(max(1, programCheckerHint(prog)))
				}
				func() {
					defer req.Reservation.releaseWorkers()
					collected[progIndex] = runTypeCheckForProgramWithWorkers(ctx, prog, req.ProjectSources, tcWorkers)
				}()
				if !shouldRetain(progIndex) && remainingBySlot[slot] == 1 {
					req.Reservation.releaseProgramCheckerMemory(prog)
				}
			}
			for ; slot < len(indices); slot++ {
				progIndex := indices[slot]
				prog := req.Programs[progIndex]
				req.Programs[progIndex] = nil
				if prog != nil && !shouldRetain(progIndex) && remainingBySlot[slot] == 1 {
					req.Reservation.releaseProgramCheckerMemory(prog)
				}
			}
			return collected
		}
		outer := req.Reservation
		counters := make([]*atomic.Int32, len(indices))
		{
			remainingByProg := make(map[*program.Program]*atomic.Int32, len(indices))
			for slot, progIndex := range indices {
				prog := req.Programs[progIndex]
				counter := remainingByProg[prog]
				if counter == nil {
					counter = &atomic.Int32{}
					remainingByProg[prog] = counter
				}
				counter.Add(1)
				counters[slot] = counter
			}
		}
		outer.beginChildPrograms(len(indices))
		defer outer.endChildProgramsReleasing(!anyRetained)
		var wg sync.WaitGroup
		var panics workerPanic
		dispatched := 0
		for slot, progIndex := range indices {
			if ctx.Err() != nil || panics.aborted.Load() {
				break
			}
			prog := req.Programs[progIndex]
			req.Programs[progIndex] = nil
			counter := counters[slot]
			counters[slot] = nil
			dispatched = slot + 1
			perChecker, count := program.EstimatedCheckerMemoryBytes(prog)
			cost := cappedMulUint64(count, perChecker, math.MaxUint64)
			checkers := max(1, programCheckerHint(prog))
			child, err := outer.acquireChildProgram(ctx, prog, checkers, cost, perChecker)
			if err != nil {
				if !shouldRetain(progIndex) && counter.Add(-1) == 0 {
					outer.releaseProgramCheckerMemory(prog)
				}
				break
			}
			if panics.aborted.Load() {
				child.finishChildReleasing(!shouldRetain(progIndex) && counter.Add(-1) == 0)
				break
			}
			programIndex := progIndex
			programRef := prog
			tcWorkers := child.grantedShards()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					release := !shouldRetain(programIndex) && counter.Add(-1) == 0
					child.finishChildReleasing(release)
				}()
				panics.run(func() {
					defer func() { programRef = nil }()
					if ctx.Err() != nil {
						return
					}
					collected[programIndex] = runTypeCheckForProgramWithWorkers(ctx, programRef, req.ProjectSources, tcWorkers)
				})
			}()
		}
		wg.Wait()
		for slot := dispatched; slot < len(indices); slot++ {
			progIndex := indices[slot]
			prog := req.Programs[progIndex]
			req.Programs[progIndex] = nil
			counter := counters[slot]
			counters[slot] = nil
			if prog != nil && counter != nil && !shouldRetain(progIndex) && counter.Add(-1) == 0 {
				outer.releaseProgramCheckerMemory(prog)
			}
		}
		panics.rethrow()
		return collected
	}
	if !req.SingleThreaded && len(indices) > 1 {
		budget := max(1, runtime.GOMAXPROCS(0))
		memBudget, maxPrograms, checkerBudget := effectiveSchedulingLimitsWithCheckerBudget(budget)
		if !req.CheckCheckerBudget {
			checkerBudget = 0
		}
		estimates := make([]int, len(indices))
		weights := make([]int, len(indices))
		perCheckerBytes := make([]uint64, len(indices))
		checkerBytes := make([]uint64, len(indices))
		totalShards, totalWeight := 0, 0
		var totalCheckerBytes uint64
		for slot, progIndex := range indices {
			prog := req.Programs[progIndex]
			checkers := programCheckerHint(prog)
			estimates[slot] = checkers
			weights[slot] = estimateProgramMemoryWeight(true, program.WeightedSourceFileUnits(prog), 0, checkers)
			totalShards += estimates[slot]
			totalWeight += weights[slot]
			if checkerBudget > 0 {
				perChecker, count := program.EstimatedCheckerMemoryBytes(prog)
				perCheckerBytes[slot] = perChecker
				cost := perChecker * uint64(count)
				checkerBytes[slot] = cost
				if totalCheckerBytes <= math.MaxUint64-cost {
					totalCheckerBytes += cost
				} else {
					totalCheckerBytes = math.MaxUint64
				}
			}
		}
		if len(indices) > maxPrograms ||
			totalShards > budget ||
			totalWeight > memBudget ||
			(checkerBudget > 0 && totalCheckerBytes > checkerBudget) {
			// Serialize concurrent type-check execution and checker-pool
			// initialization within checkerBudget. On --type-check-only runs,
			// clearing req.Programs[progIndex] releases each finished Program
			// before the next project starts, bounding live checkers as well.
			// Under ProgramPhases (such as --fix --type-check), Phase-1
			// reservations release when each project finishes type-checking so
			// the phase barrier cannot deadlock while LintPlan retains prepared
			// Programs and their warmed checkers for Phase-2 native lint.
			admission := newProgramAdmissionWithCheckerBudget(
				budget,
				maxPrograms,
				memBudget,
				checkerBudget,
			)
			if anyRetained {
				admission.disablePipelinedGC()
			}
			admission.run(
				estimates,
				weights,
				func(slot int, reservation *programReservation) {
					if ctx.Err() != nil {
						return
					}
					if checkerBudget > 0 {
						if err := reservation.acquireCheckerMemory(ctx, checkerBytes[slot], perCheckerBytes[slot]); err != nil {
							return
						}
					}
					progIndex := indices[slot]
					prog := req.Programs[progIndex]
					req.Programs[progIndex] = nil
					tcWorkers := reservation.claimShards(max(1, estimates[slot]))
					defer reservation.releaseWorkers()
					collected[progIndex] = runTypeCheckForProgramWithWorkers(ctx, prog, req.ProjectSources, tcWorkers)
				},
			)
			return collected
		}
	}
	wg := newLintWorkGroup(req.SingleThreaded)
	directWorkers := 0
	if req.SingleThreaded {
		directWorkers = 1
	}
	for _, progIndex := range indices {
		if ctx.Err() != nil {
			break
		}
		programIndex := progIndex
		program := req.Programs[programIndex]
		req.Programs[programIndex] = nil
		wg.Queue(func() {
			if ctx.Err() != nil {
				return
			}
			collected[programIndex] = runTypeCheckForProgramWithWorkers(ctx, program, req.ProjectSources, directWorkers)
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
	return runTypeCheckForProgramWithWorkers(context.Background(), prog, projectSources, 0)
}

func runTypeCheckForProgramWithContext(ctx context.Context, prog *program.Program, projectSources bool) []collectedTypeCheckDiagnostic {
	return runTypeCheckForProgramWithWorkers(ctx, prog, projectSources, 0)
}

func runTypeCheckForProgramWithWorkers(ctx context.Context, prog *program.Program, projectSources bool, maxWorkers int) []collectedTypeCheckDiagnostic {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil
	}
	diags := prog.NoEmitDiagnosticsWithWorkers(ctx, maxWorkers)
	collected := make([]collectedTypeCheckDiagnostic, 0, len(diags))
	pathCache := newTypeCheckPathCache(prog)
	relatedIdentityPath := func(file *ast.SourceFile) string {
		return pathCache.pathID(file.FileName().AsString())
	}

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

		message, identityMessage := flattenDiagnosticMessages(d, relatedIdentityPath)
		diagnostic := newTypeScriptDiagnostic(file, d, message)
		if projectSources {
			diagnostic.SourceFile = diagnosticTextSource(file)
		}
		loc := d.Loc()
		collected = append(collected, collectedTypeCheckDiagnostic{
			key: typeCheckDedupeKey{
				path:    pathCache.pathID(file.FileName().AsString()),
				code:    d.Code(),
				pos:     loc.Pos(),
				end:     loc.End(),
				message: identityMessage,
			},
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

type typeCheckPathCache struct {
	prog       *program.Program
	currentDir tspath.RootedDirectoryPath
	pathIDs    map[string]string
}

func newTypeCheckPathCache(prog *program.Program) *typeCheckPathCache {
	var currentDir tspath.RootedDirectoryPath
	if prog != nil {
		currentDir, _ = hostfs.RootedDirectoryPath(prog.CurrentDirectory())
	}
	return &typeCheckPathCache{
		prog:       prog,
		currentDir: currentDir,
	}
}

func (c *typeCheckPathCache) pathID(filePath string) string {
	if cached, ok := c.pathIDs[filePath]; ok {
		return cached
	}
	id := resolveTypeCheckFilesystemPathID(c.prog, c.currentDir, filePath)
	if c.pathIDs == nil {
		c.pathIDs = make(map[string]string)
	}
	c.pathIDs[filePath] = id
	return id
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
	var currentDir tspath.RootedDirectoryPath
	if prog != nil {
		currentDir, _ = hostfs.RootedDirectoryPath(prog.CurrentDirectory())
	}
	return resolveTypeCheckFilesystemPathID(prog, currentDir, filePath)
}

func resolveTypeCheckFilesystemPathID(prog *program.Program, currentDir tspath.RootedDirectoryPath, filePath string) string {
	filePath = tspath.NormalizePath(filePath)
	if prog == nil {
		return filePath
	}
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

func flattenDiagnosticBase(d *ast.Diagnostic) string {
	chains := d.MessageChain()
	if len(chains) == 0 {
		return d.String()
	}
	var b strings.Builder
	b.WriteString(d.String())
	for _, chain := range chains {
		flattenMessageChain(&b, chain, 1)
	}
	return b.String()
}

// flattenDiagnosticMessages builds both the display message and the
// canonical-path identity message in one pass. When RelatedInformation contains
// no file-attached entries (or every related file's canonical identity path
// matches its display path), both return the same string with zero duplicate
// formatting work.
func flattenDiagnosticMessages(d *ast.Diagnostic, relatedIdentityPath func(*ast.SourceFile) string) (display string, identity string) {
	base := flattenDiagnosticBase(d)
	relatedInfo := d.RelatedInformation()
	if len(relatedInfo) == 0 {
		return base, base
	}
	var displayBuilder strings.Builder
	var identityBuilder strings.Builder
	hasFileRelated := false
	diverged := false
	for _, related := range relatedInfo {
		relatedFile := related.File()
		if relatedFile == nil {
			continue
		}
		rawPath := relatedFile.FileName().AsString()
		idPath := relatedIdentityPath(relatedFile)
		line, _ := scanner.GetECMALineAndUTF16CharacterOfPosition(relatedFile, related.Pos())
		text := related.String()
		if !hasFileRelated {
			hasFileRelated = true
			displayBuilder.WriteString(base)
		}
		if !diverged && idPath != rawPath {
			diverged = true
			identityBuilder.WriteString(displayBuilder.String())
		}
		fmt.Fprintf(&displayBuilder, "\n  %s:%d: %s", rawPath, line+1, text)
		if diverged {
			fmt.Fprintf(&identityBuilder, "\n  %s:%d: %s", idPath, line+1, text)
		}
	}
	if !hasFileRelated {
		return base, base
	}
	display = displayBuilder.String()
	if !diverged {
		return display, display
	}
	return display, identityBuilder.String()
}

func flattenDiagnosticMessageWithRelatedPath(d *ast.Diagnostic, relatedPath func(*ast.SourceFile) string) string {
	base := flattenDiagnosticBase(d)
	relatedInfo := d.RelatedInformation()
	if len(relatedInfo) == 0 {
		return base
	}
	var b strings.Builder
	hasFileRelated := false
	for _, related := range relatedInfo {
		if related.File() != nil {
			if !hasFileRelated {
				hasFileRelated = true
				b.WriteString(base)
			}
			line, _ := scanner.GetECMALineAndUTF16CharacterOfPosition(related.File(), related.Pos())
			fmt.Fprintf(&b, "\n  %s:%d: %s", relatedPath(related.File()), line+1, related.String())
		}
	}
	if !hasFileRelated {
		return base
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
