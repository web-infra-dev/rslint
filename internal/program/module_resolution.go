package program

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

// ResolvedModuleTarget describes the result of resolving a module specifier
// without exposing or retaining the target's *ast.SourceFile.
type ResolvedModuleTarget struct {
	ResolvedPath      string
	TargetFileName    string
	TargetPathKey     tspath.PathKey
	TargetMetadata    ast.SourceFileMetaData
	InUniverse        bool
	ContentMapperStub bool
	Resolved          bool
}

// ResolveModule resolves a module specifier under this Program's compiler
// options. It returns the resolved path and, when the resolved source belongs
// to the Program universe, its exact AST generation. A resolved path outside
// the source universe therefore has ok=true and target=nil.
//
// Resolution mirrors eslint-plugin-import's resolver behavior and reports the
// Program's source file for the result when the source universe contains it.
//
// TypeScript's own resolution is the source of truth, but the Program's cache
// only covers specifiers TypeScript collected while building it: every `import`
// and `export`, plus `import()` and — in JavaScript files only — `require()`
// calls written as a bare `require` identifier with exactly one argument. A
// `require('./x')` in a TypeScript file, or a `(require)('./x')` anywhere, is
// therefore absent from that cache even though upstream resolves both, so those
// run through TypeScript's resolver here instead, under the same compiler
// options the Program uses. Only a specifier TypeScript resolves
// nowhere falls back to probing the relative specifier against the files
// already in the Program, which covers the extension-substitution cases
// upstream still treats as edges.
func (p *Program) ResolveModule(sourceFile *ast.SourceFile, source modules.Source) (string, *ast.SourceFile, bool) {
	moduleSpecifier := source.Specifier()
	if moduleSpecifier == nil || !ast.IsStringLiteralLike(moduleSpecifier) {
		return "", nil, false
	}
	return p.resolveModuleNameAt(sourceFile, moduleSpecifier.Text(), moduleSpecifier)
}

// ResolveModuleTarget resolves source from origin without returning an
// *ast.SourceFile handle, preserving target identity, metadata, and content-
// mapper stub status for AST-free cross-file summaries.
func (p *Program) ResolveModuleTarget(origin *ast.SourceFile, source modules.Source) ResolvedModuleTarget {
	moduleSpecifier := source.Specifier()
	if !p.IsValid() || !p.OwnsSourceFile(origin) || moduleSpecifier == nil || !ast.IsStringLiteralLike(moduleSpecifier) {
		return ResolvedModuleTarget{}
	}
	return p.resolveOwnedModuleTarget(origin, moduleSpecifier.Text(), resolutionMode(p, origin, moduleSpecifier))
}

// ResolveModuleFromPath resolves specifier from an origin file identified by
// path and explicit resolution mode without requiring an *ast.SourceFile handle.
func (p *Program) ResolveModuleFromPath(originPath tspath.PathKey, originFileName, specifier string, mode core.ResolutionMode) ResolvedModuleTarget {
	if !p.IsValid() {
		return ResolvedModuleTarget{}
	}
	var origin *ast.SourceFile
	if originPath != "" {
		origin = p.source.sourceFileByPath(originPath)
	}
	if origin == nil && originFileName != "" {
		origin = p.lookupSourceFileRaw(originFileName)
	}
	if origin != nil {
		return p.resolveOwnedModuleTarget(origin, specifier, mode)
	}
	if originFileName == "" && originPath != "" {
		originFileName = p.source.universeFileNameByPath(originPath)
	}
	if originFileName == "" {
		return ResolvedModuleTarget{}
	}
	p.noteExternalFSRead()
	resolvedPath := ""
	if resolved := p.source.resolveModuleName(specifier, originFileName, mode, nil); resolved != nil && resolved.IsResolved() {
		resolvedPath = resolved.ResolvedFileName.AsString()
	}
	if resolvedPath != "" {
		return p.resolvedTargetForPath(resolvedPath)
	}
	if fallbackPath, target := resolveRelativeFromDirectory(p, tspath.GetDirectoryPath(tspath.NormalizePath(originFileName)), specifier); fallbackPath != "" {
		if target != nil {
			return p.resolvedTargetForSourceFile(fallbackPath, target)
		}
		if resolved, ok := p.source.universeTargetForPath(fallbackPath); ok {
			return resolved
		}
		return ResolvedModuleTarget{
			ResolvedPath: fallbackPath,
			Resolved:     true,
		}
	}
	return ResolvedModuleTarget{}
}

func (p *Program) resolveOwnedModuleTarget(origin *ast.SourceFile, specifier string, mode core.ResolutionMode) ResolvedModuleTarget {
	p.noteExternalFSRead()

	resolvedPath := ""
	if cached := p.source.resolvedModule(origin, specifier, mode); cached != nil {
		resolvedPath = cached.ResolvedFileName.AsString()
	} else {
		resolvedPath = resolveWithModuleResolver(p, origin, specifier, mode)
	}

	if resolvedPath != "" {
		return p.resolvedTargetForPath(resolvedPath)
	}

	if fallbackPath, target := resolveRelativeFromLoadedFiles(p, origin, specifier); fallbackPath != "" {
		if target != nil {
			return p.resolvedTargetForSourceFile(fallbackPath, target)
		}
		if resolved, ok := p.source.universeTargetForPath(fallbackPath); ok {
			return resolved
		}
		return ResolvedModuleTarget{
			ResolvedPath: fallbackPath,
			Resolved:     true,
		}
	}

	return ResolvedModuleTarget{}
}

func (p *Program) resolvedTargetForPath(resolvedPath string) ResolvedModuleTarget {
	if target := p.GetSourceFileForResolvedModule(resolvedPath); target != nil {
		return p.resolvedTargetForSourceFile(resolvedPath, target)
	}
	if resolved, ok := p.source.universeTargetForPath(resolvedPath); ok {
		return resolved
	}
	return ResolvedModuleTarget{
		ResolvedPath: resolvedPath,
		Resolved:     true,
	}
}

func (p *Program) resolvedTargetForSourceFile(resolvedPath string, target *ast.SourceFile) ResolvedModuleTarget {
	return ResolvedModuleTarget{
		ResolvedPath:      resolvedPath,
		TargetFileName:    target.FileName().AsString(),
		TargetPathKey:     target.PathKey(),
		TargetMetadata:    p.source.sourceFileMetadata(target),
		InUniverse:        true,
		ContentMapperStub: target.IsContentMapperFailureStub(),
		Resolved:          true,
	}
}

// ResolveModuleNameAt resolves a candidate name with an existing reference's
// resolution mode and the same loaded-file fallback as ResolveModule. Callers
// can compare alternative spellings without constructing synthetic AST nodes.
func (p *Program) ResolveModuleNameAt(sourceFile *ast.SourceFile, specifier string, source modules.Source) (string, *ast.SourceFile, bool) {
	return p.resolveModuleNameAt(sourceFile, specifier, source.Specifier())
}

func (p *Program) resolveModuleNameAt(sourceFile *ast.SourceFile, specifier string, moduleSpecifier *ast.StringLiteralLike) (string, *ast.SourceFile, bool) {
	if !p.IsValid() || !p.OwnsSourceFile(sourceFile) || moduleSpecifier == nil || !ast.IsStringLiteralLike(moduleSpecifier) {
		return "", nil, false
	}
	return p.resolveOwnedModuleNameAt(sourceFile, specifier, moduleSpecifier)
}

// resolveOwnedModuleNameAt resolves specifier for a sourceFile and
// string-literal-like node already validated against p, avoiding repeated
// ownership lookups when resolving all references of a file.
func (p *Program) resolveOwnedModuleNameAt(sourceFile *ast.SourceFile, specifier string, moduleSpecifier *ast.StringLiteralLike) (string, *ast.SourceFile, bool) {
	p.noteExternalFSRead()
	mode := resolutionMode(p, sourceFile, moduleSpecifier)

	resolvedPath := ""
	if cached := p.source.resolvedModule(sourceFile, specifier, mode); cached != nil {
		resolvedPath = cached.ResolvedFileName.AsString()
	} else {
		// A missing cache entry means TypeScript never collected this specifier,
		// rather than that it tried and failed, so resolving it costs a walk
		// TypeScript has not already done. Specifiers TypeScript did try and fail on
		// stay failed.
		resolvedPath = resolveWithModuleResolver(p, sourceFile, specifier, mode)
	}

	if resolvedPath != "" {
		if target := p.GetSourceFileForResolvedModule(resolvedPath); target != nil {
			return resolvedPath, target, true
		}
		// TypeScript named a file the Program never loaded, such as one outside the
		// project. Callers that only need the path can still use it.
		return resolvedPath, nil, true
	}

	if resolvedPath, target := resolveRelativeFromLoadedFiles(p, sourceFile, specifier); resolvedPath != "" {
		return resolvedPath, target, true
	}

	return "", nil, false
}

// GetResolvedModulePath returns TypeScript's cached path for a complete module
// request under an explicit mode. Rules that need cache-only resolution still
// cannot discard the request's attributes at their API boundary.
func (p *Program) GetResolvedModulePath(sourceFile ast.HasFileName, source modules.Source, mode core.ResolutionMode) string {
	if source.Specifier() == nil {
		return ""
	}
	resolved := p.GetResolvedModule(sourceFile, source.Specifier().Text(), mode)
	if resolved == nil {
		return ""
	}
	return resolved.ResolvedFileName.AsString()
}

// ResolutionMode returns the module resolution mode for specifier within
// sourceFile, treating parenthesized or JSDoc-wrapped require calls as CommonJS.
func (p *Program) ResolutionMode(sourceFile *ast.SourceFile, specifier *ast.StringLiteralLike) core.ResolutionMode {
	if !p.IsValid() || !p.OwnsSourceFile(sourceFile) || specifier == nil || !ast.IsStringLiteralLike(specifier) {
		return core.ResolutionModeNone
	}
	return resolutionMode(p, sourceFile, specifier)
}

// resolutionMode answers with the mode a specifier resolves under. TypeScript
// reads a call as a `require` only when its callee is written as a bare
// `require` identifier and an unwrapped argument, and answers
// `(require)(('pkg'))` with the format of the file holding it instead. Skip
// parentheses and JavaScript's JSDoc wrappers around the callee and argument
// so a package's `require` condition stays selected for every spelling.
func resolutionMode(sourceProgram *Program, sourceFile *ast.SourceFile, moduleSpecifier *ast.StringLiteralLike) core.ResolutionMode {
	mode := sourceProgram.source.modeForUsageLocation(sourceFile, moduleSpecifier)
	return resolutionModeFor(moduleSpecifier, mode)
}

func resolutionModeFor(moduleSpecifier *ast.StringLiteralLike, mode core.ResolutionMode) core.ResolutionMode {
	if mode != core.ResolutionModeESM {
		return mode
	}
	kinds := ast.OEKParentheses
	if ast.IsInJSFile(moduleSpecifier) {
		// These assertions are synthesized from JSDoc in JavaScript;
		// authored TypeScript assertions remain visible in TypeScript files.
		kinds |= ast.OEKTypeAssertions | ast.OEKSatisfies
	}
	parent := moduleSpecifier.Parent
	for parent != nil && ast.IsOuterExpression(parent, kinds) {
		parent = parent.Parent
	}
	if isRequireCall(parent, kinds) {
		return core.ResolutionModeCommonJS
	}
	return mode
}

func isRequireCall(node *ast.Node, kinds ast.OuterExpressionKinds) bool {
	if node == nil || !ast.IsCallExpression(node) {
		return false
	}

	call := node.AsCallExpression()
	if call.Arguments == nil || len(call.Arguments.Nodes) != 1 {
		return false
	}

	callee := ast.SkipOuterExpressions(call.Expression, kinds)
	return ast.IsIdentifier(callee) && callee.Text() == "require"
}

// resolveWithModuleResolver runs TypeScript's own module resolution for a
// specifier the Program never collected, so that it answers under the same
// compiler options — `moduleSuffixes`, `paths`, `rootDirs` — every specifier
// TypeScript did collect was resolved under. It goes through the Program's own
// resolver, so a specifier several rules ask about is walked once.
func resolveWithModuleResolver(sourceProgram *Program, sourceFile *ast.SourceFile, specifier string, mode core.ResolutionMode) string {
	redirect, _, containingFile := sourceProgram.ResolutionProjectFor(sourceFile)
	if containingFile == "" {
		containingFile = sourceFile.FileName().AsString()
	}
	resolved := sourceProgram.source.resolveModuleName(specifier, containingFile, mode, redirect)
	if resolved == nil || !resolved.IsResolved() {
		return ""
	}
	return resolved.ResolvedFileName.AsString()
}

// resolveRelativeFromLoadedFiles finds the file a relative specifier names by
// probing the candidates TypeScript's own resolution would try, against the
// files in the Program universe (returning target=nil when the matched file
// belongs to another streamed source-only batch).
func resolveRelativeFromLoadedFiles(sourceProgram *Program, sourceFile *ast.SourceFile, specifier string) (string, *ast.SourceFile) {
	return resolveRelativeFromDirectory(sourceProgram, sourceFile.FileName().Directory().AsString(), specifier)
}

func resolveRelativeFromDirectory(sourceProgram *Program, originDir string, specifier string) (string, *ast.SourceFile) {
	if specifier == "" || !tspath.IsExternalModuleNameRelative(specifier) {
		return "", nil
	}

	basePath := specifier
	if tspath.PathIsAbsolute(basePath) {
		basePath = tspath.NormalizePath(basePath)
	} else {
		basePath = tspath.ResolvePath(originDir, specifier)
	}

	for _, candidate := range moduleResolutionFallbackCandidates(basePath) {
		if target := sourceProgram.GetSourceFile(candidate); target != nil {
			return target.FileName().AsString(), target
		}
		if sourceProgram.source != nil {
			if knownPath := sourceProgram.source.knownSourceFileName(candidate); knownPath != "" {
				return knownPath, nil
			}
		}
	}

	return "", nil
}

func moduleResolutionFallbackCandidates(basePath string) []string {
	ext := tspath.TryGetExtensionFromPath(basePath)
	if ext != "" {
		candidates := []string{basePath}
		withoutExt := tspath.RemoveFileExtension(basePath)
		switch ext {
		case tspath.ExtensionJs:
			candidates = append(candidates, withoutExt+tspath.ExtensionTs, withoutExt+tspath.ExtensionTsx, withoutExt+tspath.ExtensionDts)
		case tspath.ExtensionJsx:
			candidates = append(candidates, withoutExt+tspath.ExtensionTsx, withoutExt+tspath.ExtensionTs, withoutExt+tspath.ExtensionDts)
		case tspath.ExtensionMjs:
			candidates = append(candidates, withoutExt+tspath.ExtensionMts, withoutExt+tspath.ExtensionDmts, withoutExt+tspath.ExtensionTs)
		case tspath.ExtensionCjs:
			candidates = append(candidates, withoutExt+tspath.ExtensionCts, withoutExt+tspath.ExtensionDcts, withoutExt+tspath.ExtensionTs)
		}
		return candidates
	}

	return []string{
		basePath,
		basePath + tspath.ExtensionTs,
		basePath + tspath.ExtensionTsx,
		basePath + tspath.ExtensionMts,
		basePath + tspath.ExtensionCts,
		basePath + tspath.ExtensionJs,
		basePath + tspath.ExtensionJsx,
		basePath + tspath.ExtensionMjs,
		basePath + tspath.ExtensionCjs,
		basePath + tspath.ExtensionDts,
		basePath + tspath.ExtensionDmts,
		basePath + tspath.ExtensionDcts,
		tspath.CombinePaths(basePath, "index"+tspath.ExtensionTs),
		tspath.CombinePaths(basePath, "index"+tspath.ExtensionTsx),
		tspath.CombinePaths(basePath, "index"+tspath.ExtensionMts),
		tspath.CombinePaths(basePath, "index"+tspath.ExtensionCts),
		tspath.CombinePaths(basePath, "index"+tspath.ExtensionJs),
		tspath.CombinePaths(basePath, "index"+tspath.ExtensionJsx),
		tspath.CombinePaths(basePath, "index"+tspath.ExtensionMjs),
		tspath.CombinePaths(basePath, "index"+tspath.ExtensionCjs),
		tspath.CombinePaths(basePath, "index"+tspath.ExtensionDts),
		tspath.CombinePaths(basePath, "index"+tspath.ExtensionDmts),
		tspath.CombinePaths(basePath, "index"+tspath.ExtensionDcts),
	}
}
