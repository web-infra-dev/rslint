package program

import (
	"cmp"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/diagnostics"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/packagejson"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

const (
	resolutionBackendCompiler uint8 = 1
	resolutionBackendParsed   uint8 = 2
)

const (
	resolvedModuleFlagTSExtension uint8 = 1 << iota
	resolvedModuleFlagExtraExtensions
	resolvedModuleFlagExternalLibrary
	resolvedModuleFlagCustomResolution
)

const (
	resolutionDiagKindModule uint8 = iota + 1
	resolutionDiagKindTypeDirective
	resolutionDiagKindConfigParse
	resolutionDiagKindProgram
)

// ResolutionSnapshot captures the frozen module, type-directive, package-scope,
// per-file metadata, project-reference redirect, and config/program diagnostic
// state of an immutable Program generation without retaining *ast.SourceFile,
// *ast.Diagnostic, *compiler.Program, or *checker.Checker references and
// without performing any filesystem I/O.
type ResolutionSnapshot struct {
	valid           bool
	backendKind     uint8
	files           []fileResolutionEntry
	redirectOptions []*core.CompilerOptions
	modules         []moduleResolutionEntry
	typeDirectives  []typeDirectiveResolutionEntry
	packageScopes   []packageScopeEntry
	diagnostics     []resolutionDiagnosticEntry
}

type fileResolutionEntry struct {
	metadata           ast.SourceFileMetaData
	redirectSource     tspath.RootedFilePath
	redirectConfig     tspath.RootedFilePath
	redirectOptionsIdx int32
	isExternalLibrary  bool
	isDefaultLibrary   bool
}

type moduleResolutionEntry struct {
	containingFile             tspath.PathKey
	specifier                  string
	mode                       core.ResolutionMode
	present                    bool
	resolvedFileName           tspath.RootedFilePath
	resolvedPath               tspath.PathKey
	originalPath               tspath.RootedFilePath
	extension                  string
	packageID                  module.PackageId
	alternateResult            tspath.RootedFilePath
	unclaimedContentMapperFile tspath.RootedFilePath
	flags                      uint8
	diagStart                  uint32
	diagCount                  uint32
}

type typeDirectiveResolutionEntry struct {
	containingFile          tspath.PathKey
	directive               string
	mode                    core.ResolutionMode
	present                 bool
	primary                 bool
	isExternalLibraryImport bool
	resolvedFileName        tspath.RootedFilePath
	resolvedPath            tspath.PathKey
	originalPath            tspath.RootedFilePath
	packageID               module.PackageId
	diagStart               uint32
	diagCount               uint32
}

type packageScopeEntry struct {
	path            tspath.PathKey
	packageDir      tspath.RootedDirectoryPath
	directoryExists bool
	exists          bool
	parseable       bool
	header          packagejson.HeaderFields
	tsConfig        packagejson.Expected[string]
	main            packagejson.Expected[string]
	types           packagejson.Expected[string]
	typings         packagejson.Expected[string]
}

// resolutionDiagnosticEntry mirrors TypeScript's ast.EqualDiagnostics identity
// (file path, range, code, category, source, message key/text, formatted args,
// flags, message chains, and related information) while detaching *ast.SourceFile
// and *ast.Diagnostic pointers.
type resolutionDiagnosticEntry struct {
	kind               uint8
	code               int32
	category           diagnostics.Category
	skippedOnNoEmit    bool
	reportsUnnecessary bool
	reportsDeprecated  bool
	file               tspath.RootedFilePath
	pathKey            tspath.PathKey
	loc                core.TextRange
	source             string
	key                diagnostics.Key
	messageText        string
	messageArgs        []string
	messageChain       []resolutionDiagnosticEntry
	relatedInfo        []resolutionDiagnosticEntry
}

func (a resolutionDiagnosticEntry) equal(b resolutionDiagnosticEntry) bool {
	return a.kind == b.kind &&
		a.code == b.code &&
		a.category == b.category &&
		a.skippedOnNoEmit == b.skippedOnNoEmit &&
		a.reportsUnnecessary == b.reportsUnnecessary &&
		a.reportsDeprecated == b.reportsDeprecated &&
		a.file == b.file &&
		a.pathKey == b.pathKey &&
		a.loc == b.loc &&
		a.source == b.source &&
		a.key == b.key &&
		a.messageText == b.messageText &&
		slices.Equal(a.messageArgs, b.messageArgs) &&
		slices.EqualFunc(a.messageChain, b.messageChain, resolutionDiagnosticEntry.equal) &&
		slices.EqualFunc(a.relatedInfo, b.relatedInfo, resolutionDiagnosticEntry.equal)
}

// ResolutionSnapshot returns p's canonical, AST-detached resolution state,
// computing it at most once per Program generation. It does not record rule
// observations on p's ExternalReadTracker.
func (p *Program) ResolutionSnapshot() ResolutionSnapshot {
	if !p.IsValid() || p.cache == nil {
		return ResolutionSnapshot{}
	}
	p.cache.resolutionOnce.Do(func() {
		p.cache.resolution = p.source.resolutionSnapshot()
	})
	return p.cache.resolution
}

// Equals reports whether s and other represent identical compiler/parser
// resolution bindings, package scopes, redirects, and resolution diagnostics.
func (s ResolutionSnapshot) Equals(other ResolutionSnapshot) bool {
	if !s.valid || !other.valid || s.backendKind != other.backendKind {
		return false
	}
	if len(s.redirectOptions) != len(other.redirectOptions) {
		return false
	}
	if !slices.Equal(s.files, other.files) ||
		!slices.Equal(s.modules, other.modules) ||
		!slices.Equal(s.typeDirectives, other.typeDirectives) ||
		!slices.Equal(s.packageScopes, other.packageScopes) ||
		!slices.EqualFunc(s.diagnostics, other.diagnostics, resolutionDiagnosticEntry.equal) {
		return false
	}
	for i := range s.redirectOptions {
		if !s.redirectOptions[i].Equals(other.redirectOptions[i]) {
			return false
		}
	}
	return true
}

func detachResolutionDiagnostic(kind uint8, d *ast.Diagnostic) resolutionDiagnosticEntry {
	var file tspath.RootedFilePath
	var pathKey tspath.PathKey
	if sf := d.File(); sf != nil {
		file = sf.FileName()
		pathKey = sf.PathKey()
	}
	var args []string
	if rawArgs := d.MessageArgs(); len(rawArgs) > 0 {
		args = slices.Clone(rawArgs)
	}
	var chain []resolutionDiagnosticEntry
	if rawChain := d.MessageChain(); len(rawChain) > 0 {
		chain = make([]resolutionDiagnosticEntry, 0, len(rawChain))
		for _, sub := range rawChain {
			if sub != nil {
				chain = append(chain, detachResolutionDiagnostic(kind, sub))
			}
		}
	}
	var related []resolutionDiagnosticEntry
	if rawRelated := d.RelatedInformation(); len(rawRelated) > 0 {
		related = make([]resolutionDiagnosticEntry, 0, len(rawRelated))
		for _, sub := range rawRelated {
			if sub != nil {
				related = append(related, detachResolutionDiagnostic(kind, sub))
			}
		}
	}
	return resolutionDiagnosticEntry{
		kind:               kind,
		code:               d.Code(),
		category:           d.Category(),
		skippedOnNoEmit:    d.SkippedOnNoEmit(),
		reportsUnnecessary: d.ReportsUnnecessary(),
		reportsDeprecated:  d.ReportsDeprecated(),
		file:               file,
		pathKey:            pathKey,
		loc:                d.Loc(),
		source:             d.Source(),
		key:                d.MessageKey(),
		messageText:        d.MessageText(),
		messageArgs:        args,
		messageChain:       chain,
		relatedInfo:        related,
	}
}

func appendResolutionDiagnostics(
	dst []resolutionDiagnosticEntry,
	kind uint8,
	src []*ast.Diagnostic,
) ([]resolutionDiagnosticEntry, uint32, uint32) {
	if len(src) == 0 {
		return dst, 0, 0
	}
	start := uint32(len(dst))
	for _, d := range src {
		if d == nil {
			continue
		}
		dst = append(dst, detachResolutionDiagnostic(kind, d))
	}
	return dst, start, uint32(len(dst)) - start
}

func collectModuleResolutionEntries(
	resolvedModules map[tspath.PathKey]module.ModeAwareCache[*module.ResolvedModule],
	diags []resolutionDiagnosticEntry,
) ([]moduleResolutionEntry, []resolutionDiagnosticEntry) {
	if len(resolvedModules) == 0 {
		return nil, diags
	}
	total := 0
	hasAnyDiag := false
	for _, cache := range resolvedModules {
		total += len(cache)
		if !hasAnyDiag {
			for _, res := range cache {
				if res != nil && len(res.ResolutionDiagnostics) > 0 {
					hasAnyDiag = true
					break
				}
			}
		}
	}
	if total == 0 {
		return nil, diags
	}
	entries := make([]moduleResolutionEntry, 0, total)
	for containing, cache := range resolvedModules {
		for key, res := range cache {
			entry := moduleResolutionEntry{
				containingFile: containing,
				specifier:      key.Name,
				mode:           key.Mode,
			}
			if res != nil {
				entry.present = true
				entry.resolvedFileName = res.ResolvedFileName
				entry.resolvedPath = res.ResolvedPath
				entry.originalPath = res.OriginalPath
				entry.extension = res.Extension
				entry.packageID = res.PackageId
				entry.alternateResult = res.AlternateResult
				entry.unclaimedContentMapperFile = res.UnclaimedContentMapperFile
				if res.ResolvedUsingTsExtension {
					entry.flags |= resolvedModuleFlagTSExtension
				}
				if res.ResolvedUsingExtraExtensions {
					entry.flags |= resolvedModuleFlagExtraExtensions
				}
				if res.IsExternalLibraryImport {
					entry.flags |= resolvedModuleFlagExternalLibrary
				}
				if res.IsCustomResolution {
					entry.flags |= resolvedModuleFlagCustomResolution
				}
			}
			entries = append(entries, entry)
		}
	}
	slices.SortFunc(entries, func(a, b moduleResolutionEntry) int {
		if c := cmp.Compare(a.containingFile, b.containingFile); c != 0 {
			return c
		}
		if c := cmp.Compare(a.specifier, b.specifier); c != 0 {
			return c
		}
		return cmp.Compare(a.mode, b.mode)
	})
	if hasAnyDiag {
		for i := range entries {
			e := &entries[i]
			if res := resolvedModules[e.containingFile][module.ModeAwareCacheKey{Name: e.specifier, Mode: e.mode}]; res != nil && len(res.ResolutionDiagnostics) > 0 {
				diags, e.diagStart, e.diagCount = appendResolutionDiagnostics(
					diags,
					resolutionDiagKindModule,
					res.ResolutionDiagnostics,
				)
			}
		}
	}
	return entries, diags
}

func collectTypeDirectiveResolutionEntries(
	typeResolutions map[tspath.PathKey]module.ModeAwareCache[*module.ResolvedTypeReferenceDirective],
	diags []resolutionDiagnosticEntry,
) ([]typeDirectiveResolutionEntry, []resolutionDiagnosticEntry) {
	if len(typeResolutions) == 0 {
		return nil, diags
	}
	total := 0
	hasAnyDiag := false
	for _, cache := range typeResolutions {
		total += len(cache)
		if !hasAnyDiag {
			for _, res := range cache {
				if res != nil && len(res.ResolutionDiagnostics) > 0 {
					hasAnyDiag = true
					break
				}
			}
		}
	}
	if total == 0 {
		return nil, diags
	}
	entries := make([]typeDirectiveResolutionEntry, 0, total)
	for containing, cache := range typeResolutions {
		for key, res := range cache {
			entry := typeDirectiveResolutionEntry{
				containingFile: containing,
				directive:      key.Name,
				mode:           key.Mode,
			}
			if res != nil {
				entry.present = true
				entry.primary = res.Primary
				entry.isExternalLibraryImport = res.IsExternalLibraryImport
				entry.resolvedFileName = res.ResolvedFileName
				entry.resolvedPath = res.ResolvedPath
				entry.originalPath = res.OriginalPath
				entry.packageID = res.PackageId
			}
			entries = append(entries, entry)
		}
	}
	slices.SortFunc(entries, func(a, b typeDirectiveResolutionEntry) int {
		if c := cmp.Compare(a.containingFile, b.containingFile); c != 0 {
			return c
		}
		if c := cmp.Compare(a.directive, b.directive); c != 0 {
			return c
		}
		return cmp.Compare(a.mode, b.mode)
	})
	if hasAnyDiag {
		for i := range entries {
			e := &entries[i]
			if res := typeResolutions[e.containingFile][module.ModeAwareCacheKey{Name: e.directive, Mode: e.mode}]; res != nil && len(res.ResolutionDiagnostics) > 0 {
				diags, e.diagStart, e.diagCount = appendResolutionDiagnostics(
					diags,
					resolutionDiagKindTypeDirective,
					res.ResolutionDiagnostics,
				)
			}
		}
	}
	return entries, diags
}

func (b *compilerBackend) resolutionSnapshot() ResolutionSnapshot {
	raw := b.raw
	if raw == nil {
		return ResolutionSnapshot{}
	}
	sourceFiles := raw.SourceFiles()
	files := make([]fileResolutionEntry, len(sourceFiles))
	var redirectOptions []*core.CompilerOptions
	var redirectIndexByConfig map[tspath.RootedFilePath]int32
	for i, sf := range sourceFiles {
		if sf == nil {
			continue
		}
		pathKey := sf.PathKey()
		entry := fileResolutionEntry{
			metadata:           raw.GetSourceFileMetaData(pathKey),
			redirectSource:     raw.GetSourceOfProjectReferenceIfOutputIncluded(sf),
			redirectOptionsIdx: -1,
			isExternalLibrary:  raw.IsSourceFileFromExternalLibrary(sf),
			isDefaultLibrary:   raw.IsSourceFileDefaultLibrary(pathKey),
		}
		if redirect := raw.GetRedirectForResolution(sf); redirect != nil {
			cfgName := redirect.ConfigName()
			entry.redirectConfig = cfgName
			if redirectIndexByConfig == nil {
				redirectIndexByConfig = make(map[tspath.RootedFilePath]int32)
			}
			idx, ok := redirectIndexByConfig[cfgName]
			if !ok {
				idx = int32(len(redirectOptions))
				redirectOptions = append(redirectOptions, redirect.CompilerOptions())
				redirectIndexByConfig[cfgName] = idx
			}
			entry.redirectOptionsIdx = idx
		}
		files[i] = entry
	}

	var diags []resolutionDiagnosticEntry
	modules, diags := collectModuleResolutionEntries(raw.GetResolvedModules(), diags)
	typeDirectives, diags := collectTypeDirectiveResolutionEntries(raw.GetResolvedTypeReferenceDirectives(), diags)

	var pkgScopes []packageScopeEntry
	raw.PackageJsonCacheEntries(func(key tspath.PathKey, info *packagejson.InfoCacheEntry) bool {
		scope := packageScopeEntry{path: key}
		if info != nil {
			scope.packageDir = info.PackageDirectory.AsDirectoryPath()
			scope.directoryExists = info.DirectoryExists
			if contents := info.GetContents(); contents != nil {
				scope.exists = true
				scope.parseable = contents.Parseable
				scope.header = contents.HeaderFields
				scope.tsConfig = contents.TSConfig
				scope.main = contents.Main
				scope.types = contents.Types
				scope.typings = contents.Typings
			}
		}
		pkgScopes = append(pkgScopes, scope)
		return true
	})
	slices.SortFunc(pkgScopes, func(a, b packageScopeEntry) int {
		return cmp.Compare(a.path, b.path)
	})

	diags, _, _ = appendResolutionDiagnostics(diags, resolutionDiagKindConfigParse, raw.GetConfigFileParsingDiagnostics())
	diags, _, _ = appendResolutionDiagnostics(diags, resolutionDiagKindProgram, raw.GetProgramDiagnostics())

	return ResolutionSnapshot{
		valid:           true,
		backendKind:     resolutionBackendCompiler,
		files:           files,
		redirectOptions: redirectOptions,
		modules:         modules,
		typeDirectives:  typeDirectives,
		packageScopes:   pkgScopes,
		diagnostics:     diags,
	}
}

func (s *parsedBackend) resolutionSnapshot() ResolutionSnapshot {
	files := make([]fileResolutionEntry, len(s.files))
	for i, sf := range s.files {
		if sf == nil {
			continue
		}
		pathKey := sf.PathKey()
		_, isDefaultLib := s.defaultLibPaths[pathKey]
		files[i] = fileResolutionEntry{
			metadata:           s.metadataByPath[pathKey],
			redirectOptionsIdx: -1,
			isDefaultLibrary:   isDefaultLib,
		}
	}
	var diags []resolutionDiagnosticEntry
	modules, diags := collectModuleResolutionEntries(s.resolvedModules, diags)
	return ResolutionSnapshot{
		valid:       true,
		backendKind: resolutionBackendParsed,
		files:       files,
		modules:     modules,
		diagnostics: diags,
	}
}
