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
	var callerTargetByCanonicalPath map[string]string
	if len(preferredCallerTargets) > 0 {
		callerTargetByCanonicalPath = preferredCallerTargets[0]
	}
	if len(diags) == 1 {
		if diags[0].Origin == rule.DiagnosticOriginTypeScript {
			canonicalID := canonicalFilesystemPathID(diags[0].FilePath, fsys)
			if callerTarget := callerTargetByCanonicalPath[canonicalID]; callerTarget != "" {
				diags[0].FilePath = callerTarget
			}
		}
		return diags
	}
	bestIndex := make(map[typeScriptDiagnosticDedupeKey]int)
	keys := make([]typeScriptDiagnosticDedupeKey, len(diags))
	for i, diagnostic := range diags {
		if diagnostic.Origin != rule.DiagnosticOriginTypeScript {
			continue
		}
		key := typeScriptDiagnosticDedupeKey{
			path:     canonicalFilesystemPathID(diagnostic.FilePath, fsys),
			ruleName: diagnostic.RuleName,
			pos:      diagnostic.Range.Pos(),
			end:      diagnostic.Range.End(),
			message:  diagnostic.Message.Description,
		}
		keys[i] = key
		current, exists := bestIndex[key]
		if !exists || preferTypeScriptDiagnostic(diagnostic, diags[current], callerTargetByCanonicalPath[key.path], fsys) {
			bestIndex[key] = i
		}
	}

	result := diags[:0]
	for i, diagnostic := range diags {
		if diagnostic.Origin != rule.DiagnosticOriginTypeScript {
			result = append(result, diagnostic)
			continue
		}
		key := keys[i]
		if bestIndex[key] != i {
			continue
		}
		if callerTarget := callerTargetByCanonicalPath[key.path]; callerTarget != "" {
			diagnostic.FilePath = callerTarget
		}
		result = append(result, diagnostic)
	}
	clear(diags[len(result):])
	return result
}

func preferTypeScriptDiagnostic(candidate rule.RuleDiagnostic, current rule.RuleDiagnostic, callerTarget string, fsys vfs.FS) bool {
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

// allowFileWarning is the structured form of a "this CLI-specified file
// won't be linted" diagnostic. Returned by collectAllowFileWarnings so the
// emission policy (skip in --type-check-only, format with relative paths,
// etc.) can be unit-tested without capturing stderr.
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

// collectAllowFileWarnings maps target-plan explicit-file outcomes to CLI
// messages. It performs no filesystem or config lookup: target selection has
// already frozen the file identity, owner, ignore decision, existence, and
// extension support. Program membership is deliberately not consulted because
// a file outside every tsconfig can still be linted.
//
// This is a Phase-1 concern only. In --type-check-only mode the lint phase
// is skipped, so callers MUST gate emission on `!typeCheckOnly` — otherwise
// users see misleading messages like "is ignored because of a matching
// ignore pattern" while Phase 2 happily reports type errors for that same
// file. See website/docs/en/guide/type-checking.md ("type-check is not
// constrained by `files`/`ignores`").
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
