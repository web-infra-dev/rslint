package typeservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/zeebo/xxh3"
)

var nextGeneration atomic.Uint32
var (
	ErrClosed   = errors.New("type service session is closed")
	ErrPoisoned = errors.New("type service session is unusable after an internal panic")
)

// Session owns a Program view and checker handle tables until Close.
// One anchored checker supplies all objects, including cross-file declarations.
// Exclusive checker access is acquired and released per query batch.
//
// Checker lease contract:
//   - On project/LSP pools (core.CheckerLifetimeAPI), tsgo routes leases to a
//     dedicated persistent checker that does not contend with diagnostic or
//     query checkers. If that checker is later replaced (e.g. after a canceled
//     request), QueryBatch returns "type service checker identity changed" and
//     the caller must close this Session and create a new generation/session.
//   - On CLI compiler pools (compiler.checkerPool), TypeCheckerForFileExclusive
//     locks the anchor file's shard mutex directly. Callers MUST NOT invoke
//     QueryBatch concurrently with (or from within) native lint shards
//     holding exclusive checker leases on the same Program; JS typed linting
//     must run in its own phase outside native shards.
//
// Locking order: lifeMu (RLock for active operations, Lock for Close) is always
// acquired before checkMu (serializing exclusive checker access and handle maps),
// which may acquire leaf locks recordMu or sentMu (never nested with each other).
type Session struct {
	lifeMu           sync.RWMutex
	checkMu          sync.Mutex
	extraMu          sync.RWMutex
	recordMu         sync.RWMutex
	sentMu           sync.RWMutex
	poisoned         atomic.Bool
	closed           bool
	program          *program.Program
	sourceFiles      []*ast.SourceFile
	syntaxOnly       bool
	hasJSFiles       bool
	syntax           *syntaxSessionData
	anchor           *ast.SourceFile
	eligible         map[*ast.SourceFile]bool
	extraSources     map[string]*ast.SourceFile
	checker          *checker.Checker
	generation       uint32
	types            map[uint32]*checker.Type
	symbols          map[uint32]*ast.Symbol
	symbolHandles    map[*ast.Symbol]uint32
	signatures       map[uint32]*checker.Signature
	indexInfoIDs     map[*checker.IndexInfo]uint32
	recordCache      map[recordCacheKey]cachedRecord
	recordCachePrev  map[recordCacheKey]cachedRecord
	recordCacheBytes int
	// Per-SHM-slot supplemental record deduplication, guarded by leaf lock sentMu.
	// Bit i (0..maxSentMaskSlots-1) tracks cacheable supplemental records
	// already delivered to slot i at slotEpoch[i]. Two-generation rotation keeps
	// tracked entries well below each worker's 8 MiB fact LRU.
	sentMask     map[recordCacheKey]uint64
	sentMaskPrev map[recordCacheKey]uint64
	slotEpoch    [maxSentMaskSlots]atomic.Uint32
}

const (
	// Two-generation rotating cache (8 MiB active + up to 8 MiB previous = 16 MiB
	// total cap) so large sessions keep evicting cold entries without freezing.
	maxRecordCacheGenBytes = 8 << 20
	maxSentMaskSlots       = 64
	maxSentMaskGenEntries  = 16384
)

type recordCacheKey struct {
	tag uint8
	id  uint32
}

type cachedRecord struct {
	packet     []byte
	subSymbols []uint32
}

// isContextSensitiveSignatureDecl conservatively identifies declaration kinds
// whose SignatureFact fields (typeParameters, thisParameter) may be populated
// lazily during contextual checking or late-bound accessor merging.
func isContextSensitiveSignatureDecl(decl *ast.Node) bool {
	if decl == nil {
		return false
	}
	switch decl.Kind {
	case ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
		return true
	default:
		return false
	}
}

// isCacheableSignature checks whether a SignatureFact is safe to memoize for
// the rest of the Session. Must be called while holding checkMu.
// In programs with JS files, a JSDoc @type tag on a context-sensitive function
// can attach FullSignature pointing to an existing call signature whose
// typeParameters/thisParameter are mutated in place during contextual checking.
func (s *Session) isCacheableSignature(sig *checker.Signature) bool {
	if sig == nil || isContextSensitiveSignatureDecl(sig.Declaration()) {
		return false
	}
	if s.hasJSFiles && sig.Flags()&checker.SignatureFlagsConstruct == 0 &&
		(len(sig.TypeParameters()) == 0 || sig.ThisParameter() == nil) {
		return false
	}
	return true
}

// isCacheableRecord is the single authority on per-record fact immutability
// across both Go and downstream JS caches. Must be called while holding checkMu.
func (s *Session) isCacheableRecord(tag uint8, id uint32) bool {
	switch tag {
	case recordTagType:
		return s.types[id] != nil
	case recordTagSymbol:
		sym := s.symbols[id]
		return sym != nil && sym.Flags()&ast.SymbolFlagsTransient == 0
	case recordTagSignature:
		return s.isCacheableSignature(s.signatures[id])
	default:
		return false
	}
}

func (s *Session) getCachedRecord(tag uint8, id uint32) (cachedRecord, bool) {
	if tag == 0 || id == 0 {
		return cachedRecord{}, false
	}
	key := recordCacheKey{tag: tag, id: id}
	s.recordMu.RLock()
	entry, ok := s.recordCache[key]
	if !ok && s.recordCachePrev != nil {
		entry, ok = s.recordCachePrev[key]
	}
	s.recordMu.RUnlock()
	return entry, ok
}

// putCachedRecord stores an immutable encoded record. Callers must hold lifeMu.RLock.
func (s *Session) putCachedRecord(tag uint8, id uint32, packet []byte, subSymbols []uint32) {
	if tag == 0 || id == 0 || len(packet) == 0 || len(packet)+cap(subSymbols)*4+64 > maxRecordCacheGenBytes {
		return
	}
	// Right-size large packets with substantial unused backing capacity before
	// retaining them, and charge backing capacity so retained heap never exceeds
	// the per-generation budget.
	if cap(packet)-len(packet) > 1024 && cap(packet) > len(packet)+len(packet)/4 {
		packet = bytes.Clone(packet)
	}
	cost := cap(packet) + cap(subSymbols)*4 + 64
	if cost > maxRecordCacheGenBytes {
		return
	}
	s.recordMu.Lock()
	defer s.recordMu.Unlock()
	key := recordCacheKey{tag: tag, id: id}
	if _, exists := s.recordCache[key]; exists {
		return
	}
	if s.recordCacheBytes+cost > maxRecordCacheGenBytes {
		s.recordCachePrev = s.recordCache
		s.recordCache = make(map[recordCacheKey]cachedRecord)
		s.recordCacheBytes = 0
	}
	if s.recordCache == nil {
		s.recordCache = make(map[recordCacheKey]cachedRecord)
	}
	s.recordCache[key] = cachedRecord{packet: packet, subSymbols: subSymbols}
	s.recordCacheBytes += cost
}

func directRecordCacheKey(req Request) (uint8, uint32, bool) {
	tag := recordTag(req.operation())
	if tag == 0 {
		return 0, 0, false
	}
	switch r := req.(type) {
	case *TypeRequest:
		return tag, r.ID, true
	case *SymbolRequest:
		return tag, r.ID, true
	case *SignatureRequest:
		return tag, r.ID, true
	default:
		return 0, 0, false
	}
}

// syntaxSessionData stores detached value metadata, source text, and a weak
// reference to each admitted SourceFile AST so syntax-only sessions never
// retain a Program or compiler SourceFile, reusing the live AST while the
// Program remains reachable and lazily caching a freshly parsed detached AST
// once it has been reclaimed.
type syntaxSessionData struct {
	currentDirectory string
	compilerOptions  json.RawMessage
	languageVersion  core.ScriptTarget
	caseSensitivity  tspath.CaseSensitivity
	files            map[string]*syntaxSourceEntry
	orderOnce        sync.Once
	order            []string
	byKeyOnce        sync.Once
	byKey            map[string]string
	onParse          atomic.Pointer[func()]
}

type syntaxSourceEntry struct {
	fileName     string
	path         tspath.PathKey
	text         string
	hash         xxh3.Uint128
	parseOptions ast.SourceFileParseOptions
	scriptKind   core.ScriptKind
	desc         Source

	weakSource weak.Pointer[ast.SourceFile]
	parseOnce  sync.Once
	parsed     *ast.SourceFile
}

// canReuseSyntaxSource reports whether f is a bound, untransformed AST that
// matches parser.ParseSourceFile + binder.BindSourceFile + Hash restoration
// identically so weak reuse and post-GC detached parsing never diverge.
func canReuseSyntaxSource(f *ast.SourceFile) bool {
	if f == nil || !f.IsBound() {
		return false
	}
	return f.ContentMapper() == "" &&
		f.SpanMap() == nil &&
		f.OriginalText() == f.Text() &&
		f.VirtualFileName() == "" &&
		len(f.DiagnosticDirectives()) == 0 &&
		len(f.SupplementalSourceFiles()) == 0 &&
		f.CanonicalSourceFile() == nil
}

func (e *syntaxSourceEntry) sourceFile(onParse *atomic.Pointer[func()]) *ast.SourceFile {
	if sf := e.weakSource.Value(); sf != nil {
		return sf
	}
	e.parseOnce.Do(func() {
		parsed := parser.ParseSourceFile(e.parseOptions, e.text, e.scriptKind)
		if parsed != nil {
			parsed.Hash = e.hash
			binder.BindSourceFile(parsed)
		}
		e.parsed = parsed
		if e.parsed != nil && onParse != nil {
			if fn := onParse.Load(); fn != nil && *fn != nil {
				(*fn)()
			}
		}
	})
	return e.parsed
}

func (d *syntaxSessionData) sortedOrder() []string {
	d.orderOnce.Do(func() {
		order := make([]string, 0, len(d.files))
		for fileName := range d.files {
			order = append(order, fileName)
		}
		slices.Sort(order)
		d.order = order
	})
	return d.order
}

func (d *syntaxSessionData) lookupByKey() map[string]string {
	d.byKeyOnce.Do(func() {
		order := d.sortedOrder()
		byKey := make(map[string]string, len(order)*3)
		for _, fileName := range order {
			entry := d.files[fileName]
			byKey[tspath.NormalizePath(fileName)] = fileName
			if pathKey := string(entry.path); pathKey != "" {
				byKey[pathKey] = fileName
			}
			byKey[hostfs.PathKey(fileName, d.currentDirectory, d.caseSensitivity).AsString()] = fileName
		}
		d.byKey = byKey
	})
	return d.byKey
}

func (d *syntaxSessionData) lookup(name string) *syntaxSourceEntry {
	if d == nil {
		return nil
	}
	if entry := d.files[name]; entry != nil {
		return entry
	}
	byKey := d.lookupByKey()
	if canonical, ok := byKey[tspath.NormalizePath(name)]; ok {
		return d.files[canonical]
	}
	if canonical, ok := byKey[hostfs.PathKey(name, d.currentDirectory, d.caseSensitivity).AsString()]; ok {
		return d.files[canonical]
	}
	return nil
}

type PackageNameEntry struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

type Descriptor struct {
	SyntaxOnly        bool               `json:"syntaxOnly,omitempty,omitzero"`
	Generation        uint32             `json:"generation"`
	CurrentDirectory  string             `json:"currentDirectory"`
	CompilerOptions   json.RawMessage    `json:"compilerOptions"`
	LanguageVersion   core.ScriptTarget  `json:"languageVersion,omitempty,omitzero"`
	Sources           []Source           `json:"sources"`
	DiagnosticSources []Source           `json:"diagnosticSources,omitempty"`
	PackageNames      []PackageNameEntry `json:"packageNames"`
}

type Source struct {
	ImpliedNodeFormat core.ResolutionMode `json:"impliedNodeFormat,omitempty,omitzero"`
	LanguageVersion   core.ScriptTarget   `json:"languageVersion,omitempty,omitzero"`
	CheckJSDirective  *checkJSDirective   `json:"checkJsDirective,omitempty"`
	FileName          string              `json:"fileName"`
	Path              string              `json:"path"`
	Packages          []string            `json:"packages"`
	External          bool                `json:"external"`
	DefaultLibrary    bool                `json:"defaultLibrary"`
	IsDeclarationFile bool                `json:"isDeclarationFile"`
}

type checkJSDirective struct {
	Enabled bool `json:"enabled"`
	End     int  `json:"end"`
	Pos     int  `json:"pos"`
}

// Binding authorizes one eligible lint target. Dependency nodes remain valid
// semantic operands; binding identity is not part of immutable fact cache keys.
type Binding struct {
	Scope
	SourceFileName string `json:"sourceFileName"`
}

// New accepts exact Program sources explicitly admitted for typed rules.
// Checker capability alone is never eligibility.
func New(ctx context.Context, p *program.Program, eligible []*ast.SourceFile) (*Session, error) {
	return newSession(ctx, p, eligible, false)
}

// NewSyntaxOnly exposes the admitted files' compiler syntax without authorizing
// a type checker, including when the underlying Program also serves typed files.
func NewSyntaxOnly(ctx context.Context, p *program.Program, eligible []*ast.SourceFile) (*Session, error) {
	return newSession(ctx, p, eligible, true)
}

func newSession(ctx context.Context, p *program.Program, eligible []*ast.SourceFile, syntaxOnly bool) (*Session, error) {
	if !p.IsValid() || len(eligible) == 0 {
		return nil, errors.New("type services require a bound Program and explicitly eligible sources")
	}
	if syntaxOnly {
		options := json.RawMessage("{}")
		languageVersion := core.ScriptTargetLatest
		if opts := p.Options(); opts != nil {
			var err error
			options, err = json.Marshal(compilerOptions(opts))
			if err != nil {
				return nil, err
			}
			if opts.Target != core.ScriptTargetNone {
				languageVersion = opts.Target
			}
		}
		currentDir := p.CurrentDirectory()
		caseSensitivity := tspath.CaseInsensitive
		if p.FS() != nil {
			caseSensitivity = p.FS().CaseSensitivity()
		}
		data := &syntaxSessionData{
			currentDirectory: currentDir,
			compilerOptions:  options,
			languageVersion:  languageVersion,
			caseSensitivity:  caseSensitivity,
			files:            make(map[string]*syntaxSourceEntry, len(eligible)),
		}
		for _, f := range eligible {
			if !p.OwnsSourceFile(f) {
				return nil, errors.New("ineligible or foreign type service source")
			}
			fileName := f.FileName().AsString()
			if _, exists := data.files[fileName]; exists {
				continue
			}
			var weakSource weak.Pointer[ast.SourceFile]
			if canReuseSyntaxSource(f) {
				weakSource = weak.Make(f)
			}
			entry := &syntaxSourceEntry{
				fileName:     fileName,
				path:         f.PathKey(),
				text:         f.Text(),
				hash:         f.Hash,
				parseOptions: f.ParseOptions(),
				scriptKind:   f.ScriptKind,
				desc:         syntaxSource(f),
				weakSource:   weakSource,
			}
			data.files[fileName] = entry
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return &Session{
			syntaxOnly: true,
			syntax:     data,
			generation: nextGeneration.Add(1),
		}, nil
	}
	s := &Session{
		program:     p,
		sourceFiles: slices.Clone(p.SourceFiles()),
		anchor:      eligible[0],
		eligible:    make(map[*ast.SourceFile]bool, len(eligible)),
		generation:  nextGeneration.Add(1),
	}
	for _, f := range eligible {
		if !p.OwnsSourceFile(f) || !p.CanProvideTypeChecker(f) {
			return nil, errors.New("ineligible or foreign type service source")
		}
		s.eligible[f] = true
	}
	for _, f := range s.sourceFiles {
		if ast.IsSourceFileJS(f) {
			s.hasJSFiles = true
			break
		}
	}
	if q := p.CompilerQueries(); q != nil {
		s.recordExtraSource(q.ConfigSourceFile())
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Session) recordExtraSource(f *ast.SourceFile) {
	if f == nil {
		return
	}
	s.extraMu.Lock()
	defer s.extraMu.Unlock()
	if s.extraSources == nil {
		s.extraSources = make(map[string]*ast.SourceFile)
	}
	fileName := f.FileName().AsString()
	s.extraSources[fileName] = f
	if path := string(f.PathKey()); path != "" {
		s.extraSources[path] = f
	}
	if norm := tspath.NormalizePath(fileName); norm != "" {
		s.extraSources[norm] = f
	}
}

func (s *Session) extraSource(name string) *ast.SourceFile {
	s.extraMu.RLock()
	defer s.extraMu.RUnlock()
	if s.extraSources == nil {
		return nil
	}
	if f := s.extraSources[name]; f != nil {
		return f
	}
	if f := s.extraSources[tspath.NormalizePath(name)]; f != nil {
		return f
	}
	if s.program != nil {
		cs := hostfs.VFSCaseSensitivity(s.program.FS())
		if path := hostfs.PathKey(name, s.program.CurrentDirectory(), cs).AsString(); path != "" {
			return s.extraSources[path]
		}
	}
	return nil
}

// SetOnSyntaxParse installs an observer invoked the first time each syntax-only
// session entry parses and caches its detached SourceFile AST.
func (s *Session) SetOnSyntaxParse(onParse func()) {
	if s == nil {
		return
	}
	s.lifeMu.RLock()
	defer s.lifeMu.RUnlock()
	if s.closed || !s.syntaxOnly || s.syntax == nil {
		return
	}
	if onParse == nil {
		s.syntax.onParse.Store(nil)
		return
	}
	s.syntax.onParse.Store(&onParse)
}

func (s *Session) sourceFile(name string) *ast.SourceFile {
	if s.syntaxOnly {
		if entry := s.syntax.lookup(name); entry != nil {
			return entry.sourceFile(&s.syntax.onParse)
		}
		return nil
	}
	if f := s.program.GetSourceFile(name); f != nil {
		return f
	}
	return s.extraSource(name)
}

func (s *Session) diagnosticSources() []Source {
	s.extraMu.RLock()
	defer s.extraMu.RUnlock()
	if len(s.extraSources) == 0 {
		return nil
	}
	seen := make(map[*ast.SourceFile]bool, len(s.extraSources))
	files := make([]*ast.SourceFile, 0, len(s.extraSources))
	for _, f := range s.extraSources {
		if f != nil && !seen[f] {
			seen[f] = true
			files = append(files, f)
		}
	}
	slices.SortFunc(files, func(a, b *ast.SourceFile) int {
		return strings.Compare(a.FileName().AsString(), b.FileName().AsString())
	})
	sources := make([]Source, len(files))
	for i, f := range files {
		sources[i] = syntaxSource(f)
	}
	return sources
}

// Close waits for any in-flight operations to finish before releasing references.
func (s *Session) Close() {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	s.closed = true
	s.program = nil
	s.sourceFiles = nil
	s.syntax = nil
	s.anchor = nil
	s.checker = nil
	s.eligible = nil
	s.extraMu.Lock()
	s.extraSources = nil
	s.extraMu.Unlock()
	s.types = nil
	s.symbols = nil
	s.symbolHandles = nil
	s.signatures = nil
	s.indexInfoIDs = nil
	s.sentMu.Lock()
	s.sentMask = nil
	s.sentMaskPrev = nil
	for i := range s.slotEpoch {
		s.slotEpoch[i].Store(0)
	}
	s.sentMu.Unlock()
	s.recordMu.Lock()
	s.recordCache = nil
	s.recordCachePrev = nil
	s.recordCacheBytes = 0
	s.recordMu.Unlock()
}

func (s *Session) isClosed() bool {
	if s.closed {
		return true
	}
	if s.syntaxOnly {
		return s.syntax == nil
	}
	return s.program == nil
}

func (s *Session) BindTarget(file *ast.SourceFile) (Binding, error) {
	s.lifeMu.RLock()
	defer s.lifeMu.RUnlock()
	if s.isClosed() {
		return Binding{}, ErrClosed
	}
	if s.syntaxOnly {
		if file == nil {
			return Binding{}, errors.New("source is not eligible for typed rules")
		}
		entry := s.syntax.files[file.FileName().AsString()]
		if entry == nil || entry.path != file.PathKey() {
			return Binding{}, errors.New("source is not eligible for typed rules")
		}
		return Binding{Scope{Generation: s.generation}, entry.fileName}, nil
	}
	if !s.eligible[file] {
		return Binding{}, errors.New("source is not eligible for typed rules")
	}
	return Binding{Scope{Generation: s.generation}, file.FileName().AsString()}, nil
}

// Source returns the exact immutable Program source for a valid generation.
func (s *Session) Source(generation uint32, name string) (*ast.SourceFile, error) {
	s.lifeMu.RLock()
	defer s.lifeMu.RUnlock()
	if s.isClosed() {
		return nil, ErrClosed
	}
	if generation != s.generation {
		return nil, errors.New("stale type service generation")
	}
	file := s.sourceFile(name)
	if s.syntaxOnly && file == nil {
		return nil, errors.New("foreign syntax service source")
	}
	return file, nil //nolint:nilnil // A missing Program source is a legitimate result.
}

// SyntaxDescriptor opens only the requested target for a file-scoped reader.
func (s *Session) SyntaxDescriptor(file *ast.SourceFile) (Descriptor, error) {
	s.lifeMu.RLock()
	defer s.lifeMu.RUnlock()
	if s.isClosed() {
		return Descriptor{}, ErrClosed
	}
	if !s.syntaxOnly || file == nil {
		return Descriptor{}, errors.New("foreign syntax projection target")
	}
	entry := s.syntax.files[file.FileName().AsString()]
	if entry == nil || entry.path != file.PathKey() {
		return Descriptor{}, errors.New("foreign syntax projection target")
	}
	d := s.syntaxDescriptor()
	d.Sources = []Source{entry.desc}
	return d, nil
}

// SyntaxDescriptorForFile opens only the requested target file name for a
// syntax-only session without requiring the caller to retain an *ast.SourceFile.
func (s *Session) SyntaxDescriptorForFile(fileName string) (Descriptor, error) {
	s.lifeMu.RLock()
	defer s.lifeMu.RUnlock()
	if s.isClosed() {
		return Descriptor{}, ErrClosed
	}
	if !s.syntaxOnly {
		return Descriptor{}, errors.New("foreign syntax projection target")
	}
	entry := s.syntax.files[fileName]
	if entry == nil {
		return Descriptor{}, errors.New("foreign syntax projection target")
	}
	d := s.syntaxDescriptor()
	d.Sources = []Source{entry.desc}
	return d, nil
}

func (s *Session) syntaxDescriptor() Descriptor {
	return Descriptor{
		SyntaxOnly:       true,
		Generation:       s.generation,
		CurrentDirectory: s.syntax.currentDirectory,
		CompilerOptions:  s.syntax.compilerOptions,
		LanguageVersion:  s.syntax.languageVersion,
		PackageNames:     []PackageNameEntry{},
	}
}

// SourceLanguageVersion returns the per-source ScriptTarget override when f's
// parsed ScriptKind dictates a distinct languageVersion (JSON -> ES2015,
// matching TypeScript's parseJsonText), or 0 to inherit Descriptor.LanguageVersion.
func SourceLanguageVersion(f *ast.SourceFile) core.ScriptTarget {
	if f != nil && ast.IsJsonSourceFile(f) {
		return core.ScriptTargetES2015
	}
	return core.ScriptTargetNone
}

func syntaxSource(f *ast.SourceFile) Source {
	source := Source{
		FileName:          f.FileName().AsString(),
		Path:              string(f.PathKey()),
		LanguageVersion:   SourceLanguageVersion(f),
		IsDeclarationFile: f.IsDeclarationFile,
	}
	if directive := f.CheckJsDirective; directive != nil {
		positions := f.GetPositionMap()
		source.CheckJSDirective = &checkJSDirective{
			Enabled: directive.Enabled,
			End:     positions.UTF8ToUTF16(directive.Range.End()),
			Pos:     positions.UTF8ToUTF16(directive.Range.Pos()),
		}
	}
	return source
}

func (s *Session) Descriptor() (Descriptor, error) {
	s.lifeMu.RLock()
	defer s.lifeMu.RUnlock()
	if s.isClosed() {
		return Descriptor{}, ErrClosed
	}
	if s.syntaxOnly {
		d := s.syntaxDescriptor()
		order := s.syntax.sortedOrder()
		d.Sources = make([]Source, 0, len(order))
		for _, fileName := range order {
			d.Sources = append(d.Sources, s.syntax.files[fileName].desc)
		}
		return d, nil
	}
	opts := s.program.Options()
	if opts == nil {
		opts = &core.CompilerOptions{}
	}
	options, err := json.Marshal(compilerOptions(opts))
	if err != nil {
		return Descriptor{}, err
	}
	languageVersion := opts.GetEmitScriptTarget()
	d := Descriptor{
		Generation:        s.generation,
		CurrentDirectory:  s.program.CurrentDirectory(),
		CompilerOptions:   options,
		LanguageVersion:   languageVersion,
		Sources:           make([]Source, 0, len(s.sourceFiles)),
		DiagnosticSources: s.diagnosticSources(),
	}
	pkgBySource, pkgEntries := s.program.PackageNames()
	resolution := opts.GetModuleResolutionKind()
	isNodeResolution := core.ModuleResolutionKindNode16 <= resolution && resolution <= core.ModuleResolutionKindNodeNext
	for _, f := range s.sourceFiles {
		d.Sources = append(d.Sources, s.source(f, pkgBySource[f.PathKey()], isNodeResolution))
	}
	d.PackageNames = make([]PackageNameEntry, len(pkgEntries))
	for i, entry := range pkgEntries {
		d.PackageNames[i] = PackageNameEntry{
			Path: string(entry.Path),
			Name: entry.Name,
		}
	}
	return d, nil
}

// orderedPathsJSON marshals tsgo's OrderedMap[string, []string] under stdlib
// encoding/json while preserving insertion key order. collections.OrderedMap
// only implements go-json-experiment/json.MarshalerTo, so stdlib encoding/json
// would otherwise serialize it as `{}`.
type orderedPathsJSON struct {
	m *collections.OrderedMap[string, []string]
}

func (p *orderedPathsJSON) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	for k, v := range p.m.Entries() {
		if !first {
			buf.WriteByte(',')
		}
		first = false
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		if v == nil {
			v = []string{}
		}
		vb, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(vb)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// Embed the native options and override enum/map fields whose Go JSON encoding
// differs from TypeScript's JS CompilerOptions representation.
type compilerOptionsJSON struct {
	*core.CompilerOptions
	JSX             string            `json:"jsx,omitempty"`
	ModuleDetection string            `json:"moduleDetection,omitempty"`
	NewLine         *int              `json:"newLine,omitempty"`
	Paths           *orderedPathsJSON `json:"paths,omitempty"`
}

func compilerOptions(opts *core.CompilerOptions) compilerOptionsJSON {
	options := compilerOptionsJSON{
		CompilerOptions: opts,
		JSX: map[core.JsxEmit]string{
			core.JsxEmitPreserve:    "Preserve",
			core.JsxEmitReact:       "React",
			core.JsxEmitReactNative: "ReactNative",
			core.JsxEmitReactJSX:    "ReactJSX",
			core.JsxEmitReactJSXDev: "ReactJSXDev",
		}[opts.Jsx],
		ModuleDetection: map[core.ModuleDetectionKind]string{
			core.ModuleDetectionKindAuto:   "Auto",
			core.ModuleDetectionKindLegacy: "Legacy",
			core.ModuleDetectionKindForce:  "Force",
		}[opts.ModuleDetection],
	}
	if opts.NewLine != core.NewLineKindNone {
		value := int(opts.NewLine) - 1
		options.NewLine = &value
	}
	if opts.Paths != nil {
		options.Paths = &orderedPathsJSON{m: opts.Paths}
	}
	return options
}

var formatExtensions = []string{
	tspath.ExtensionMts,
	tspath.ExtensionMjs,
	tspath.ExtensionDmts,
	tspath.ExtensionCts,
	tspath.ExtensionCjs,
	tspath.ExtensionDcts,
}

func (s *Session) source(f *ast.SourceFile, packages []string, isNodeResolution bool) Source {
	source := syntaxSource(f)
	source.Packages = packages
	source.External = s.program.IsSourceFileFromExternalLibrary(f)
	source.DefaultLibrary = s.program.IsSourceFileDefaultLibrary(f)
	if isNodeResolution ||
		strings.Contains(source.FileName, "/node_modules/") || tspath.FileExtensionIsOneOf(source.FileName, formatExtensions) {
		source.ImpliedNodeFormat = s.program.SourceFileMetadata(f).ImpliedNodeFormat
	}
	return source
}

func (s *Session) jsDocHeritageOptions() jsDocHeritageOptions {
	if s.program == nil {
		return jsDocHeritageOptions{}
	}
	opts := s.program.Options()
	if opts == nil {
		return jsDocHeritageOptions{}
	}
	return jsDocHeritageOptions{
		strictNullChecks:         opts.GetStrictOptionValue(opts.StrictNullChecks),
		noUncheckedIndexedAccess: opts.NoUncheckedIndexedAccess == core.TSTrue,
	}
}

// Query returns one authoritative answer, with shallow facts for its direct handles.
// Returned packet slices may alias immutable session cache entries and must be
// treated as read-only by callers.
func (s *Session) Query(ctx context.Context, q Query) ([]byte, error) {
	packets, err := s.QueryBatch(ctx, []Query{q})
	if err != nil {
		return nil, err
	}
	return packets[0], nil
}

func isNodeRecordRequest(req Request) (*NodeRequest, bool) {
	if req.operation() != "nodeRecord" {
		return nil, false
	}
	r, ok := req.(*NodeRequest)
	return r, ok
}

// QueryBatch resolves syntax before acquiring a short exclusive checker lease.
// Concurrent calls to QueryBatch and Close are synchronized via lifeMu.
// Returned packet slices may alias immutable session cache entries and must be
// treated as read-only by callers.
func (s *Session) QueryBatch(ctx context.Context, queries []Query) (packets [][]byte, err error) {
	// Only panics inside checkBatch (while holding checkMu) may touch or
	// corrupt the checker and therefore poison the session. Panics outside
	// checkBatch are still recovered as errors without poisoning s.checker.
	defer func() {
		if value := recover(); value != nil {
			packets = nil
			err = fmt.Errorf("type service: %v", value)
		}
	}()
	if s.poisoned.Load() {
		return nil, ErrPoisoned
	}
	if len(queries) > 256 {
		return nil, errors.New("type service batch exceeds 256 queries")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.lifeMu.RLock()
	defer s.lifeMu.RUnlock()
	if s.poisoned.Load() {
		return nil, ErrPoisoned
	}
	if s.isClosed() {
		return nil, ErrClosed
	}
	p := s.program
	for _, q := range queries {
		if q.Generation != s.generation {
			return nil, errors.New("stale or foreign type service handle")
		}
		if q.Request == nil {
			return nil, errors.New("missing type service request")
		}
		if s.syntaxOnly {
			if _, ok := isNodeRecordRequest(q.Request); !ok {
				return nil, errors.New("semantic queries require a typed project")
			}
		}
	}
	natives := make([]*ast.Node, len(queries))
	resolvedFiles := make([]*ast.SourceFile, len(queries))
	for i, q := range queries {
		if ref := requestNode(q.Request); ref != nil {
			f := s.sourceFile(ref.File)
			if s.syntaxOnly && f == nil {
				return nil, errors.New("foreign syntax service source")
			}
			_, isNodeRec := isNodeRecordRequest(q.Request)
			_, isProgram := q.Request.(*ProgramRequest)
			if isNodeRec && ref.Token != nil {
				return nil, errors.New("node record requires an indexed compiler node")
			}
			if !s.syntaxOnly && !isNodeRec && !isProgram && f != nil && p != nil && !p.OwnsSourceFile(f) {
				return nil, errors.New("semantic queries require a source file in Program")
			}
			resolvedFiles[i] = f
			natives[i], err = resolveNode(f, *ref)
			if err != nil {
				return nil, err
			}
		}
	}
	results := make([]Result, len(queries))
	records := make([][]Record, len(queries))
	topCacheable := make([]bool, len(queries))
	packets = make([][]byte, len(queries))
	// Pre-fill syntax-only nodeRecord queries and cached direct-record hits in a
	// single pass so interleaved hits never fracture checkBatch into multiple
	// exclusive checker leases.
	for i, q := range queries {
		if _, ok := isNodeRecordRequest(q.Request); ok {
			results[i] = nodeFacts(resolvedFiles[i], natives[i])
			continue
		}
		if tag, id, isRec := directRecordCacheKey(q.Request); isRec {
			if cached, ok := s.getCachedRecord(tag, id); ok {
				packets[i] = cached.packet
			}
		}
	}
	// Program diagnostics may acquire multiple checker shards; run them outside
	// the single-file exclusive checker lease while preserving request order.
	for start := 0; start < len(queries); {
		if s.poisoned.Load() {
			return nil, ErrPoisoned
		}
		if packets[start] != nil || results[start] != nil {
			start++
			continue
		}
		if r, ok := queries[start].Request.(*ProgramRequest); ok {
			results[start], err = s.runProgramQuery(ctx, p, r, natives[start])
			if err != nil {
				return nil, err
			}
			start++
			continue
		}
		end := start + 1
		for end < len(queries) {
			if _, ok := queries[end].Request.(*ProgramRequest); ok {
				break
			}
			end++
		}
		if err = s.checkBatch(ctx, queries[start:end], natives[start:end], packets[start:end], results[start:end], records[start:end], topCacheable[start:end]); err != nil {
			return nil, err
		}
		start = end
	}
	if s.poisoned.Load() {
		return nil, ErrPoisoned
	}
	for i, result := range results {
		if s.poisoned.Load() {
			return nil, ErrPoisoned
		}
		if packets[i] != nil {
			continue
		}
		if p != nil {
			materializeReferences(p, result)
			for j := range records[i] {
				if records[i][j].packet == nil {
					materializeReferences(p, records[i][j].Fact)
				}
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for j := range records[i] {
			if records[i][j].packet != nil {
				continue
			}
			encoded, encErr := EncodePacket(records[i][j].Fact)
			if encErr != nil {
				return nil, encErr
			}
			if records[i][j].cacheable {
				s.putCachedRecord(recordTag(records[i][j].Op), records[i][j].ID, encoded, recordSubSymbols(records[i][j].Fact))
			} else {
				markPacketNonCacheable(encoded)
			}
			records[i][j].packet = encoded
		}
		packets[i], err = EncodeReply(result, records[i])
		if err != nil {
			return nil, err
		}
		if tag, id, isRec := directRecordCacheKey(queries[i].Request); isRec && len(records[i]) == 0 {
			if topCacheable[i] {
				s.putCachedRecord(tag, id, packets[i], recordSubSymbols(result))
			} else {
				markPacketNonCacheable(packets[i])
			}
		}
	}
	return packets, nil
}

func recordSubSymbols(fact Result) []uint32 {
	switch value := fact.(type) {
	case *TypeFact:
		if value == nil {
			return nil
		}
		var sub []uint32
		if value.Symbol != 0 {
			sub = append(sub, value.Symbol)
		}
		if value.AliasSymbol != 0 {
			sub = append(sub, value.AliasSymbol)
		}
		return sub
	case *SignatureFact:
		if value == nil || (len(value.Parameters) == 0 && value.ThisParameter == 0) {
			return nil
		}
		sub := make([]uint32, 0, len(value.Parameters)+1)
		for _, parameter := range value.Parameters {
			if parameter != 0 {
				sub = append(sub, parameter)
			}
		}
		if value.ThisParameter != 0 {
			sub = append(sub, value.ThisParameter)
		}
		return sub
	default:
		return nil
	}
}

func materializeReferences(p *program.Program, result Result) {
	switch fact := result.(type) {
	case *EncodedTypeNode:
		fact.origins = nodeRefs(p, fact.parseNodes)
		fact.parseNodes = nil
	case *TypeDetails:
		fact.rootRef = nodeReference(p, fact.rootNode)
		fact.labelRefs = nodeRefs(p, fact.labels)
		fact.rootNode = nil
		fact.labels = nil
	case *SymbolFact:
		if fact.nodes != nil {
			fact.Declarations = make([]NodeRef, 0, len(fact.nodes))
			for _, node := range fact.nodes {
				ref := nodeReference(p, node)
				if ref == nil {
					continue
				}
				fact.Declarations = append(fact.Declarations, *ref)
				if node == fact.valueNode {
					fact.ValueDeclaration = ref
				}
			}
		}
		if fact.ValueDeclaration == nil {
			fact.ValueDeclaration = nodeReference(p, fact.valueNode)
		}
		fact.nodes = nil
		fact.valueNode = nil
	case *SignatureFact:
		fact.Declaration = nodeReference(p, fact.node)
		fact.node = nil
	case IndexInfos:
		for i := range fact {
			fact[i].Declaration = nodeReference(p, fact[i].node)
			fact[i].node = nil
		}
	case OptionalIndexInfos:
		if fact.Present {
			materializeReferences(p, fact.Infos)
		}
	}
}

func (s *Session) checkBatch(ctx context.Context, queries []Query, natives []*ast.Node, packets [][]byte, results []Result, records [][]Record, topCacheable []bool) error {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	if s.poisoned.Load() {
		return ErrPoisoned
	}
	// Mark the session poisoned while still holding checkMu so any goroutine
	// waiting on checkMu is happens-before guaranteed to observe ErrPoisoned
	// instead of touching a potentially inconsistent checker.
	defer func() {
		if value := recover(); value != nil {
			s.poisoned.Store(true)
			panic(value)
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	c, done := s.program.TypeCheckerForFileExclusive(core.WithCheckerLifetime(ctx, core.CheckerLifetimeAPI), s.anchor)
	defer done()
	if err := ctx.Err(); err != nil {
		return err
	}
	if c == nil {
		return errors.New("program cannot provide type services")
	}
	if c.WasCanceled() {
		return fmt.Errorf("%w: type service checker was canceled", ErrClosed)
	}
	if s.checker == nil {
		s.checker = c
		s.types = make(map[uint32]*checker.Type)
		s.symbols = make(map[uint32]*ast.Symbol)
		s.signatures = make(map[uint32]*checker.Signature)
	} else if c != s.checker {
		return fmt.Errorf("%w: type service checker identity changed", ErrClosed)
	}
	for i, q := range queries {
		if packets[i] != nil || results[i] != nil {
			continue
		}
		if s.poisoned.Load() {
			return ErrPoisoned
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		results[i], err = s.execute(ctx, c, q.Request, natives[i])
		if err != nil {
			return err
		}
		if c.WasCanceled() {
			return fmt.Errorf("%w: type service checker was canceled", ErrClosed)
		}
		if tag, id, isRec := directRecordCacheKey(q.Request); isRec {
			topCacheable[i] = s.isCacheableRecord(tag, id)
		}
		if !q.SkipRecords {
			records[i], err = s.directRecords(ctx, c, q.Request.operation(), results[i])
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// runProgramQuery isolates checker-backed Program diagnostics so a panic inside
// tsgo's shared checker pool still poisons the session.
func (s *Session) runProgramQuery(ctx context.Context, p *program.Program, r *ProgramRequest, native *ast.Node) (Result, error) {
	switch r.Op {
	case "globalDiagnostics", "semanticDiagnostics", "declarationDiagnostics":
		defer func() {
			if value := recover(); value != nil {
				s.poisoned.Store(true)
				panic(value)
			}
		}()
	}
	return programQuery(ctx, s, p, r, native)
}

func (s *Session) typeByID(id uint32) (*checker.Type, error) {
	t := s.types[id]
	if t == nil {
		return nil, errors.New("invalid type handle")
	}
	return t, nil
}

func (s *Session) symbolByID(id uint32) (*ast.Symbol, error) {
	v := s.symbols[id]
	if v == nil {
		return nil, errors.New("invalid symbol handle")
	}
	return v, nil
}

func (s *Session) signatureByID(id uint32) (*checker.Signature, error) {
	v := s.signatures[id]
	if v == nil {
		return nil, errors.New("invalid signature handle")
	}
	return v, nil
}

func (s *Session) typeID(t *checker.Type) uint32 {
	if t == nil {
		return 0
	}
	id := uint32(t.Id())
	s.types[id] = t
	return id
}

func (s *Session) symbolID(v *ast.Symbol) uint32 {
	if v == nil {
		return 0
	}
	if s.symbolHandles == nil {
		s.symbolHandles = make(map[*ast.Symbol]uint32)
	}
	if id, ok := s.symbolHandles[v]; ok {
		return id
	}
	id := uint32(len(s.symbolHandles)) + 1
	s.symbolHandles[v] = id
	s.symbols[id] = v
	return id
}

func (s *Session) signatureID(v *checker.Signature) uint32 {
	if v == nil {
		return 0
	}
	id := uint32(v.Id())
	s.signatures[id] = v
	return id
}

func (s *Session) typeIDs(types []*checker.Type) Handles {
	if types == nil {
		return nil
	}
	ids := make(Handles, len(types))
	for i, t := range types {
		ids[i] = s.typeID(t)
	}
	return ids
}

func (s *Session) symbolIDs(symbols []*ast.Symbol) Handles {
	ids := make(Handles, len(symbols))
	for i, symbol := range symbols {
		ids[i] = s.symbolID(symbol)
	}
	return ids
}

func symbolName(symbol *ast.Symbol) string {
	return ast.EscapeInternalSymbolName(ast.SymbolName(symbol))
}

func (s *Session) namedSymbols(symbols []*ast.Symbol) NamedSymbols {
	result := make(NamedSymbols, len(symbols))
	for i, symbol := range symbols {
		result[i] = NamedSymbol{ID: s.symbolID(symbol), Name: symbolName(symbol)}
	}
	return result
}

func (s *Session) indexInfo(info *checker.IndexInfo) IndexInfo {
	if s.indexInfoIDs == nil {
		s.indexInfoIDs = make(map[*checker.IndexInfo]uint32)
	}
	id := s.indexInfoIDs[info]
	if id == 0 {
		id = uint32(len(s.indexInfoIDs)) + 1
		s.indexInfoIDs[info] = id
	}
	return IndexInfo{
		ID:         id,
		KeyType:    s.typeID(info.KeyType()),
		Type:       s.typeID(info.ValueType()),
		IsReadonly: info.IsReadonly(),
		node:       info.Declaration(),
	}
}

// ShrinkProgramCheckers releases non-anchor checkers on a one-shot reclaimable
// Program pool after native linting has joined, returning the number of checker
// instances actually released.
func (s *Session) ShrinkProgramCheckers() int {
	if s == nil {
		return 0
	}
	s.lifeMu.RLock()
	defer s.lifeMu.RUnlock()
	if s.closed || s.syntaxOnly || s.program == nil || !s.program.HasReclaimableCheckerPool() {
		return 0
	}
	before := s.program.ConfiguredCheckerCount()
	if before <= 1 {
		return 0
	}
	s.program.ShrinkCheckersAfterNative(s.anchor)
	after := s.program.ConfiguredCheckerCount()
	return max(0, before-after)
}
