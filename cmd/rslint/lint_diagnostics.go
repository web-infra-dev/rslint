package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/rule"
)

type typeScriptDiagnosticDedupeKey struct {
	path     string
	ruleName string
	pos      int
	end      int
	message  string
}

func hasTypeScriptDiagnostics(diags []rule.RuleDiagnostic) bool {
	for i := range diags {
		if diags[i].Origin == rule.DiagnosticOriginTypeScript {
			return true
		}
	}
	return false
}

// deduplicateTypeScriptDiagnostics joins the lint-target syntax path and the
// program-wide type-check path. A file governed by a config without a tsconfig
// can be parsed into a source-only rslint Program while also belonging to another
// config's ts-go Program; --type-check legitimately visits both, but the same TypeScript
// diagnostic must be reported once.
func deduplicateTypeScriptDiagnostics(
	diags []rule.RuleDiagnostic,
	fsys vfs.FS,
	preferredCallerTargets ...map[string]string,
) []rule.RuleDiagnostic {
	if len(diags) == 0 {
		return diags
	}
	firstTS := -1
	tsCount := 0
	for i := range diags {
		if diags[i].Origin == rule.DiagnosticOriginTypeScript {
			if firstTS < 0 {
				firstTS = i
			}
			tsCount++
		}
	}
	if tsCount == 0 {
		return diags
	}
	var callerTargetByCanonicalPath map[string]string
	if len(preferredCallerTargets) > 0 {
		callerTargetByCanonicalPath = preferredCallerTargets[0]
	}
	if tsCount == 1 {
		canonicalID := canonicalFilesystemPathID(diags[firstTS].FilePath, fsys)
		if callerTarget := callerTargetByCanonicalPath[canonicalID]; callerTarget != "" {
			diags[firstTS].FilePath = callerTarget
		}
		return diags
	}
	canonicalPathCache := make(map[string]string)
	canonicalIDFor := func(filePath string) string {
		if id, ok := canonicalPathCache[filePath]; ok {
			return id
		}
		id := canonicalFilesystemPathID(filePath, fsys)
		canonicalPathCache[filePath] = id
		return id
	}
	bestIndex := make(map[typeScriptDiagnosticDedupeKey]int, tsCount)
	tsKeys := make([]typeScriptDiagnosticDedupeKey, 0, tsCount)
	for i := firstTS; i < len(diags); i++ {
		diagnostic := &diags[i]
		if diagnostic.Origin != rule.DiagnosticOriginTypeScript {
			continue
		}
		key := typeScriptDiagnosticDedupeKey{
			path:     canonicalIDFor(diagnostic.FilePath),
			ruleName: diagnostic.RuleName,
			pos:      diagnostic.Range.Pos(),
			end:      diagnostic.Range.End(),
			message:  diagnostic.Message.Description,
		}
		tsKeys = append(tsKeys, key)
		current, exists := bestIndex[key]
		if !exists || preferTypeScriptDiagnostic(diagnostic, &diags[current], callerTargetByCanonicalPath[key.path]) {
			bestIndex[key] = i
		}
	}

	writeIdx := firstTS
	tsIdx := 0
	for i := firstTS; i < len(diags); i++ {
		diagnostic := &diags[i]
		if diagnostic.Origin != rule.DiagnosticOriginTypeScript {
			if writeIdx != i {
				diags[writeIdx] = *diagnostic
			}
			writeIdx++
			continue
		}
		key := tsKeys[tsIdx]
		tsIdx++
		if bestIndex[key] != i {
			continue
		}
		if callerTarget := callerTargetByCanonicalPath[key.path]; callerTarget != "" {
			diagnostic.FilePath = callerTarget
		}
		if writeIdx != i {
			diags[writeIdx] = *diagnostic
		}
		writeIdx++
	}
	clear(diags[writeIdx:])
	return diags[:writeIdx]
}

func preferTypeScriptDiagnostic(candidate *rule.RuleDiagnostic, current *rule.RuleDiagnostic, callerTarget string) bool {
	if callerTarget != "" {
		candidateIsCaller := rslintconfig.ExactPathID(candidate.FilePath) == rslintconfig.ExactPathID(callerTarget)
		currentIsCaller := rslintconfig.ExactPathID(current.FilePath) == rslintconfig.ExactPathID(callerTarget)
		if candidateIsCaller != currentIsCaller {
			return candidateIsCaller
		}
	}
	candidatePath := tspath.NormalizePath(candidate.FilePath)
	currentPath := tspath.NormalizePath(current.FilePath)
	if candidatePath != currentPath {
		return candidatePath < currentPath
	}
	return false
}

// allowFileWarningKind categorizes why a CLI-specified file won't have lint
// rules applied. These are Phase-1 (lint) concepts; Phase 2 (type-check) is
// not affected by them (it runs program-wide regardless of CLI scope and
// rslint ignores).
type allowFileWarningKind int

const (
	allowFileNotFound allowFileWarningKind = iota
	allowFileIgnored
	allowFileUnsupported
)

// allowFileWarning records why the linter skipped an explicitly requested file.
type allowFileWarning struct {
	Path string // absolute, normalized — matches what was put in allowFiles
	Kind allowFileWarningKind
}

// formatAllowFileWarning renders an allowFileWarning for stderr emission,
// resolving the absolute path against comparePathOptions. Returns "" for
// unknown kinds so callers can safely ignore the empty case.
func formatAllowFileWarning(w allowFileWarning, currentDirectory tspath.RootedDirectoryPath, cs tspath.CaseSensitivity) string {
	rel := tspath.ConvertToRelativePath(w.Path, currentDirectory, cs)
	// Keep each notice on one line even if the path contains terminal controls.
	if strings.IndexFunc(rel, func(r rune) bool { return !strconv.IsPrint(r) }) >= 0 {
		rel = strconv.Quote(rel)
	}
	switch w.Kind {
	case allowFileNotFound:
		return fmt.Sprintf("warning: %s was not found, skipping", rel)
	case allowFileIgnored:
		return fmt.Sprintf("warning: %s is ignored because of a matching ignore pattern", rel)
	case allowFileUnsupported:
		return fmt.Sprintf("warning: %s is an unsupported file type, skipping", rel)
	}
	return ""
}

// collectAllowFileWarnings classifies skipped files using the target plan
// without repeating filesystem or config lookups. A file outside every
// tsconfig can still be linted, so program membership is irrelevant here.
//
// handleLintCommand decides whether to print these notices. --quiet hides
// them, and --type-check-only skips the lint phase they describe.
func collectAllowFileWarnings(
	outcomes []target.ExplicitFileOutcome,
) []allowFileWarning {
	if len(outcomes) == 0 {
		return nil
	}

	var out []allowFileWarning
	for _, outcome := range outcomes {
		var kind allowFileWarningKind
		switch {
		case outcome.Ignored:
			kind = allowFileIgnored
		case !outcome.Exists:
			kind = allowFileNotFound
		case !outcome.Supported:
			kind = allowFileUnsupported
		default:
			continue
		}
		out = append(out, allowFileWarning{Path: outcome.Path, Kind: kind})
	}
	return out
}

// shouldShortCircuitMachineOutput preserves the diagnostics-only formats'
// empty-output behavior when Phase 1 visits no files. The default format does
// not use this path because its start line must always receive a terminal
// status.
//
// Any type-check mode (`--type-check` or `--type-check-only`) must NOT take
// the short-circuit: Phase 2 runs program-wide and is not gated by the CLI
// lint-target plan that drives lintedFileCount, so lintedFileCount==0 is a
// normal state in which Phase 2 may still have produced diagnostics.
// Short-circuiting there would silently drop type errors that the user
// explicitly asked for — see website/docs/en/guide/type-checking.md.
func shouldShortCircuitMachineOutput(typeCheckOnly, typeCheck, scopeRestricted bool, lintedFileCount int32) bool {
	if typeCheckOnly || typeCheck {
		return false
	}
	return scopeRestricted && lintedFileCount == 0
}
