package linter

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/api/encoder"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/languages/js/estree"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/typeservice"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

// The opaque session and binding identify the actual Program without loading
// its descriptor or compiler syntax. Flags are available to ordinary probes.
type EslintPluginFileTypeServices struct {
	SyntaxOnly             bool                `json:"syntaxOnly,omitempty,omitzero"`
	Binding                typeservice.Binding `json:"binding"`
	Session                string              `json:"session"`
	EmitDecoratorMetadata  bool                `json:"emitDecoratorMetadata,omitempty,omitzero"`
	ExperimentalDecorators bool                `json:"experimentalDecorators,omitempty,omitzero"`
	IsolatedDeclarations   bool                `json:"isolatedDeclarations,omitempty,omitzero"`
}

// EslintPluginTypeRequest opens a Program descriptor, projects one target's
// origins, issues a finite query batch, or reads an exact source. Open and
// projection may be combined on first use. The transports own attachments.
type EslintPluginTypeRequest struct {
	Session      string              `json:"session"`
	Generation   uint32              `json:"generation"`
	Open         bool                `json:"open,omitempty,omitzero"`
	Projection   *string             `json:"projection,omitempty"`
	Queries      []typeservice.Query `json:"queries,omitempty"`
	Source       *string             `json:"source,omitempty"`
	MetadataOnly bool                `json:"metadataOnly,omitempty,omitzero"`
}

type EslintPluginTypeResult struct {
	Status     string                      `json:"status,omitempty"`
	Descriptor *typeservice.Descriptor     `json:"descriptor,omitempty"`
	Projection *EslintPluginTypeProjection `json:"projection,omitempty"`
	Packets    [][]byte                    `json:"packets,omitempty"`
	Source     *EslintPluginTypeSource     `json:"source,omitempty"`
}

// EslintPluginTypeProjectionMeta carries the JSON-serializable origin tables
// without inline Tree bytes so transports can attach Tree as binary data
// without importing internal/languages/js/estree.
type EslintPluginTypeProjectionMeta struct {
	estree.OriginTables
}

const (
	binaryOriginsMagic        uint32 = 0x314F5452 // "RTO1" little-endian
	binaryOriginsFlagDenseRev uint32 = 1 << 0
	binaryOriginsHeaderWords         = 8
	binaryOriginsMaxDenseRev         = 1 << 24
)

// EncodeBinaryOrigins encodes OriginTables into a compact little-endian
// 4-byte-aligned binary payload ("RTO1") for native IPC attachment transfer.
//
// Layout (all uint32 little-endian):
//
//	[0] magic = 0x314F5452 ("RTO1")
//	[1] flags: bit 0 = dense reverse array (flat[tsIdx] = estreeID, 0 absent);
//	           otherwise packed (tsIdx, estreeID) pairs
//	[2] len(Origins)
//	[3] reverseCount (dense array length when bit 0 set, else pair count)
//	[4] len(FirstTokens)
//	[5] len(Aliases)
//	[6] len(SequenceMembers)
//	[7] len(ChainAliases)
//
// Sections follow immediately in header order:
//   - Origins: [originsLen]uint32
//   - Reverse: [reverseCount]uint32 (dense) or [reverseCount*2]uint32 (pairs)
//   - FirstTokens: [firstTokensCount*2]uint32 (estreeID, firstTokenOf)
//   - Aliases: [aliasesCount*5]uint32 (index, sequence, count, start, end)
//   - SequenceMembers: for each group: seqID, memberCount, members[0..memberCount-1]
//   - ChainAliases: [chainAliasesCount*5]uint32 (index, origin, expression, start, end)
func (m EslintPluginTypeProjectionMeta) EncodeBinaryOrigins() []byte {
	useDenseReverse := true
	var maxReverseKey uint32
	for k, v := range m.Reverse {
		if v == 0 {
			useDenseReverse = false
			break
		}
		if k > maxReverseKey {
			maxReverseKey = k
		}
	}
	var reverseCount int
	var reverseWords int
	if len(m.Reverse) == 0 {
		useDenseReverse = true
		reverseCount = 0
		reverseWords = 0
	} else if useDenseReverse {
		denseLen := uint64(maxReverseKey) + 1
		if denseLen <= 2*uint64(len(m.Reverse))+256 && denseLen <= binaryOriginsMaxDenseRev {
			reverseCount = int(denseLen)
			reverseWords = reverseCount
		} else {
			useDenseReverse = false
		}
	}
	if !useDenseReverse {
		reverseCount = len(m.Reverse)
		reverseWords = reverseCount * 2
	}

	seqMembersWords := 0
	for _, members := range m.SequenceMembers {
		seqMembersWords += 2 + len(members)
	}

	totalWords := binaryOriginsHeaderWords +
		len(m.Origins) +
		reverseWords +
		len(m.FirstTokens)*2 +
		len(m.Aliases)*5 +
		seqMembersWords +
		len(m.ChainAliases)*5

	buf := make([]byte, totalWords*4)
	put := func(wordIdx int, v uint32) {
		binary.LittleEndian.PutUint32(buf[wordIdx*4:], v)
	}

	var flags uint32
	if useDenseReverse {
		flags |= binaryOriginsFlagDenseRev
	}
	put(0, binaryOriginsMagic)
	put(1, flags)
	put(2, uint32(len(m.Origins)))
	put(3, uint32(reverseCount))
	put(4, uint32(len(m.FirstTokens)))
	put(5, uint32(len(m.Aliases)))
	put(6, uint32(len(m.SequenceMembers)))
	put(7, uint32(len(m.ChainAliases)))

	pos := binaryOriginsHeaderWords
	for _, v := range m.Origins {
		put(pos, v)
		pos++
	}
	if useDenseReverse {
		for k, v := range m.Reverse {
			put(pos+int(k), v)
		}
		pos += reverseWords
	} else {
		for k, v := range m.Reverse {
			put(pos, k)
			put(pos+1, v)
			pos += 2
		}
	}
	for k, v := range m.FirstTokens {
		put(pos, k)
		put(pos+1, v)
		pos += 2
	}
	for _, a := range m.Aliases {
		put(pos, a.Index)
		put(pos+1, a.Sequence)
		put(pos+2, a.Count)
		put(pos+3, a.Start)
		put(pos+4, a.End)
		pos += 5
	}
	for seqID, members := range m.SequenceMembers {
		put(pos, seqID)
		put(pos+1, uint32(len(members)))
		pos += 2
		for _, member := range members {
			put(pos, member)
			pos++
		}
	}
	for _, c := range m.ChainAliases {
		put(pos, c.Index)
		put(pos+1, c.Origin)
		put(pos+2, c.Expression)
		put(pos+3, c.Start)
		put(pos+4, c.End)
		pos += 5
	}
	return buf
}

type EslintPluginTypeProjection struct {
	EslintPluginTypeProjectionMeta
	Tree []byte `json:"tree"`
}

var ErrPluginTypeSessionClosed = errors.New("type service session is stale or closed")

// PluginTypeFailure preserves lifecycle status through native IPC and LSP,
// independently from their generic error message presentation.
func PluginTypeFailure(err error) *EslintPluginTypeResult {
	switch {
	case errors.Is(err, ErrPluginTypeSessionClosed), errors.Is(err, typeservice.ErrClosed):
		return &EslintPluginTypeResult{Status: "closed"}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return &EslintPluginTypeResult{Status: "cancelled"}
	}
	return nil
}

type EslintPluginTypeSource struct {
	FileName        string            `json:"fileName"`
	Path            string            `json:"path,omitempty"`
	LanguageVersion core.ScriptTarget `json:"languageVersion,omitempty,omitzero"`
	Tree            []byte            `json:"tree,omitempty"`
}

type linkedSessionCtx struct {
	parent context.Context
	ctx    context.Context
	cancel context.CancelCauseFunc
	stop   func() bool
}

type pluginTypeSession struct {
	syntaxOnly      bool
	mu              sync.RWMutex
	session         *typeservice.Session
	program         *program.Program // nil for syntax-only sessions; cleared on close
	perCheckerBytes uint64           // estimated per-checker bytes for typed sessions
	generation      uint32
	descriptor      func() (typeservice.Descriptor, error)
	targets         map[string]pluginTypeTarget
	ctx             context.Context
	cancel          context.CancelFunc
	linkedMu        sync.Mutex
	linkedQuery     atomic.Pointer[linkedSessionCtx]
	linkedBatch     atomic.Pointer[linkedSessionCtx]
}

// acquireQueryContext returns a context cancelled when either caller ctx or
// entry.ctx cancels, caching the derived context per long-lived caller context
// (JSON IPC and SHM-RPC each pass one stable channel context) to avoid
// per-query WithCancelCause + AfterFunc allocations and mutexes.
// Caller must hold entry.mu.RLock().
func (e *pluginTypeSession) acquireQueryContext(ctx context.Context, batch bool) (context.Context, func()) {
	if ctx.Err() != nil {
		return ctx, nil
	}
	slot := &e.linkedQuery
	if batch {
		slot = &e.linkedBatch
	}
	if linked := slot.Load(); linked != nil {
		// linked.parent is guaranteed to be a pointer context or empty stdlib
		// Background/TODO context (checked before storing), so interface
		// equality never panics even if ctx is non-comparable or wraps one
		// (e.g. context.WithoutCancel).
		if linked.parent == ctx {
			return linked.ctx, nil
		}
		return newPerQueryContext(ctx, e.ctx)
	}
	if !isCacheableContext(ctx) {
		return newPerQueryContext(ctx, e.ctx)
	}
	e.linkedMu.Lock()
	linked := slot.Load()
	if linked == nil {
		qCtx, cancel := context.WithCancelCause(ctx)
		stop := context.AfterFunc(e.ctx, func() { cancel(ErrPluginTypeSessionClosed) })
		linked = &linkedSessionCtx{
			parent: ctx,
			ctx:    qCtx,
			cancel: cancel,
			stop:   stop,
		}
		slot.Store(linked)
	}
	e.linkedMu.Unlock()
	if linked.parent == ctx {
		return linked.ctx, nil
	}
	return newPerQueryContext(ctx, e.ctx)
}

func isCacheableContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	if ctx == context.Background() || ctx == context.TODO() {
		return true
	}
	return reflect.TypeOf(ctx).Kind() == reflect.Pointer
}

func newPerQueryContext(ctx, sessionCtx context.Context) (context.Context, func()) {
	queryCtx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(sessionCtx, func() { cancel(ErrPluginTypeSessionClosed) })
	return queryCtx, func() {
		stop()
		cancel(nil)
	}
}

func (e *pluginTypeSession) releaseLinkedContexts() {
	for _, slot := range [...]*atomic.Pointer[linkedSessionCtx]{&e.linkedQuery, &e.linkedBatch} {
		if linked := slot.Swap(nil); linked != nil {
			linked.stop()
			linked.cancel(nil)
		}
	}
}

type pluginTypeTarget struct {
	// file is nil for syntax-only targets so syntax-only leases never retain
	// a Program or compiler SourceFile; QueryEslintPluginTypes obtains the
	// lazily cached detached AST via session.Source on demand.
	file       *ast.SourceFile
	sourceType string
}

var pluginTypeSessions = struct {
	sync.RWMutex
	byID map[string]*pluginTypeSession
}{byID: make(map[string]*pluginTypeSession)}

// estreeBuilderPool reuses estree.Builder scratch across on-demand origin
// projections and detached plugin frame materialization. Reset clears all
// source references and caps retained columns at 4 MiB before returning each
// Builder to the pool.
var estreeBuilderPool = sync.Pool{
	New: func() any {
		return new(estree.Builder)
	},
}

// pluginTypeLease contains opaque registry identities, never detached compiler
// pointers. Closing it cancels pending reads before releasing the producer.
type pluginTypeLease struct {
	once           sync.Once
	ids            []string
	syntaxIDs      []string
	release        ReleaseFunc
	onSyntaxClosed func()
}

type programCheckerAnchor struct {
	program     *program.Program
	anchorBytes uint64
}

type programCheckerShrink struct {
	program           *program.Program
	slotsDropped      int
	releasedBytes     uint64
	materializedBytes uint64
	anchorBytes       uint64
}

func (l *pluginTypeLease) setSyntaxSessionHooks(onParse func(), onClose func()) {
	if l == nil || len(l.syntaxIDs) == 0 || (onParse == nil && onClose == nil) {
		return
	}
	l.onSyntaxClosed = onClose
	if onParse == nil {
		return
	}
	for _, id := range l.syntaxIDs {
		pluginTypeSessions.RLock()
		entry := pluginTypeSessions.byID[id]
		if entry != nil {
			entry.mu.RLock()
		}
		pluginTypeSessions.RUnlock()
		if entry != nil {
			if entry.session != nil {
				entry.session.SetOnSyntaxParse(onParse)
			}
			entry.mu.RUnlock()
		}
	}
}

func (l *pluginTypeLease) close() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		release := l.release
		l.release = nil
		onSyntaxClosed := l.onSyntaxClosed
		l.onSyntaxClosed = nil
		if release != nil {
			defer release()
		}
		if onSyntaxClosed != nil {
			defer onSyntaxClosed()
		}
		for _, id := range slices.Concat(l.ids, l.syntaxIDs) {
			pluginTypeSessions.Lock()
			entry := pluginTypeSessions.byID[id]
			delete(pluginTypeSessions.byID, id)
			pluginTypeSessions.Unlock()
			if entry != nil {
				func() {
					entry.cancel()
					entry.mu.Lock()
					defer entry.mu.Unlock()
					entry.releaseLinkedContexts()
					if entry.session != nil {
						entry.session.Close()
					}
					entry.program = nil
					entry.targets = nil
				}()
			}
		}
	})
}

func (l *pluginTypeLease) typedPluginAnchors() []programCheckerAnchor {
	if l == nil || len(l.ids) == 0 {
		return nil
	}
	var (
		anchors []programCheckerAnchor
		seen    map[*program.Program]struct{}
	)
	for _, id := range l.ids {
		pluginTypeSessions.RLock()
		entry := pluginTypeSessions.byID[id]
		var (
			prog       *program.Program
			perChecker uint64
		)
		if entry != nil {
			entry.mu.RLock()
			prog = entry.program
			perChecker = entry.perCheckerBytes
			entry.mu.RUnlock()
		}
		pluginTypeSessions.RUnlock()
		if prog == nil || perChecker == 0 {
			continue
		}
		if len(anchors) == 0 {
			anchors = append(anchors, programCheckerAnchor{program: prog, anchorBytes: perChecker})
			continue
		}
		if len(anchors) == 1 && anchors[0].program == prog {
			continue
		}
		if seen == nil {
			seen = make(map[*program.Program]struct{}, len(l.ids))
			seen[anchors[0].program] = struct{}{}
		}
		if _, dup := seen[prog]; dup {
			continue
		}
		seen[prog] = struct{}{}
		anchors = append(anchors, programCheckerAnchor{program: prog, anchorBytes: perChecker})
	}
	return anchors
}

func (l *pluginTypeLease) shrinkCheckersAfterNative() (slotsDropped int, shrinks []programCheckerShrink) {
	if l == nil || len(l.ids) == 0 {
		return 0, nil
	}
	for _, id := range l.ids {
		pluginTypeSessions.RLock()
		entry := pluginTypeSessions.byID[id]
		var (
			session    *typeservice.Session
			prog       *program.Program
			perChecker uint64
		)
		if entry != nil {
			entry.mu.RLock()
			session = entry.session
			prog = entry.program
			perChecker = entry.perCheckerBytes
			entry.mu.RUnlock()
		}
		pluginTypeSessions.RUnlock()
		if session == nil {
			continue
		}
		slots, materialized := session.ShrinkProgramCheckers()
		if slots <= 0 {
			continue
		}
		slotsDropped += slots
		if perChecker > 0 {
			shrinks = append(shrinks, programCheckerShrink{
				program:           prog,
				slotsDropped:      slots,
				releasedBytes:     cappedMulUint64(slots, perChecker, math.MaxUint64),
				materializedBytes: cappedMulUint64(materialized, perChecker, math.MaxUint64),
				anchorBytes:       perChecker,
			})
		}
	}
	return slotsDropped, shrinks
}

//nolint:nilnil // No eligible plugin targets require no semantic lease.
func bindPluginTypeServices(ctx context.Context, plan *LintPlan, inputs []EslintPluginFileInput) (*pluginTypeLease, error) {
	if plan == nil || len(inputs) == 0 {
		return nil, nil
	}
	lease := &pluginTypeLease{}
	transferred := false
	defer func() {
		if !transferred {
			lease.close()
		}
	}()
	var (
		firstTypedProg       *program.Program
		firstTypedPerChecker uint64
		seenTypedProgs       map[*program.Program]uint64
	)
	cursor := 0
	for _, p := range plan.programs {
		type matchedInput struct {
			file  *ast.SourceFile
			input *EslintPluginFileInput
		}
		var typed, syntax []matchedInput
		for _, file := range p.files {
			if file.rules == nil || len(file.rules.plugins) == 0 {
				continue
			}
			if cursor >= len(inputs) {
				break
			}
			input := &inputs[cursor]
			cursor++
			if !p.program.IsValid() || input.SourceFile == nil {
				continue
			}
			if input.TypeServicesEnabled && p.program.CanProvideTypeChecker(file.file) {
				typed = append(typed, matchedInput{file: file.file, input: input})
			} else {
				syntax = append(syntax, matchedInput{file: file.file, input: input})
			}
		}
		bindGroup := func(items []matchedInput, syntaxOnly bool) error {
			if len(items) == 0 {
				return nil
			}
			admitted := make([]*ast.SourceFile, len(items))
			for i, item := range items {
				admitted[i] = item.file
			}
			var (
				session   *typeservice.Session
				createErr error
			)
			if syntaxOnly {
				session, createErr = typeservice.NewSyntaxOnly(ctx, p.program, admitted)
			} else {
				session, createErr = typeservice.New(ctx, p.program, admitted)
			}
			if createErr != nil {
				return createErr
			}
			options := p.program.Options()
			emitDecoratorMetadata := !syntaxOnly && options != nil && options.EmitDecoratorMetadata.IsTrue()
			experimentalDecorators := !syntaxOnly && options != nil && options.ExperimentalDecorators.IsTrue()
			isolatedDeclarations := !syntaxOnly && options != nil && options.IsolatedDeclarations.IsTrue()
			var scopeLibs []string
			if !syntaxOnly {
				scopeLibs = scopeanalysis.ResolveScopeLibs(options)
			}
			var (
				sessionProg     *program.Program
				perCheckerBytes uint64
			)
			if !syntaxOnly {
				sessionProg = p.program
				if firstTypedProg == nil {
					firstTypedProg = p.program
					perCheckerBytes, _ = program.EstimatedCheckerMemoryBytes(p.program)
					firstTypedPerChecker = perCheckerBytes
				} else if p.program == firstTypedProg {
					perCheckerBytes = firstTypedPerChecker
				} else {
					if seenTypedProgs == nil {
						seenTypedProgs = map[*program.Program]uint64{firstTypedProg: firstTypedPerChecker}
					}
					if cached, dup := seenTypedProgs[p.program]; dup {
						perCheckerBytes = cached
					} else {
						perCheckerBytes, _ = program.EstimatedCheckerMemoryBytes(p.program)
						seenTypedProgs[p.program] = perCheckerBytes
					}
				}
			}
			id := fmt.Sprintf("%016x%016x", rand.Uint64(), rand.Uint64())
			entry := &pluginTypeSession{
				syntaxOnly:      syntaxOnly,
				session:         session,
				program:         sessionProg,
				perCheckerBytes: perCheckerBytes,
				descriptor:      sync.OnceValues(session.Descriptor),
				targets:         make(map[string]pluginTypeTarget, len(items)),
			}
			for _, item := range items {
				binding, bindErr := session.BindTarget(item.file)
				if bindErr != nil {
					session.Close()
					return bindErr
				}
				entry.generation = binding.Generation
				var targetFile *ast.SourceFile
				if !syntaxOnly {
					targetFile = item.file
				}
				entry.targets[binding.SourceFileName] = pluginTypeTarget{
					file:       targetFile,
					sourceType: item.input.pluginSourceType(),
				}
				item.input.TypeServices = &EslintPluginFileTypeServices{
					SyntaxOnly:             syntaxOnly,
					Binding:                binding,
					Session:                id,
					EmitDecoratorMetadata:  emitDecoratorMetadata,
					ExperimentalDecorators: experimentalDecorators,
					IsolatedDeclarations:   isolatedDeclarations,
				}
				if !syntaxOnly {
					needsResolve := item.input.Scope == nil || !item.input.Scope.TypeScript ||
						(item.file != nil && item.file.LanguageVariant == core.LanguageVariantJSX && (options == nil || options.ConfigFilePath == ""))
					if needsResolve {
						item.input.Scope = scopeanalysis.ResolvePluginScopeWithLanguageOptions(options, item.file, true, scopeLibs, item.input.normalizedLanguageOptions)
					} else {
						item.input.Scope.Lib = scopeLibs
					}
				}
			}
			registerPluginTypeSession(id, entry)
			if syntaxOnly {
				lease.syntaxIDs = append(lease.syntaxIDs, id)
			} else {
				lease.ids = append(lease.ids, id)
			}
			return nil
		}
		if err := bindGroup(typed, false); err != nil {
			return nil, err
		}
		if err := bindGroup(syntax, true); err != nil {
			return nil, err
		}
	}
	if len(lease.ids) == 0 && len(lease.syntaxIDs) == 0 {
		return nil, nil
	}
	transferred = true
	return lease, nil
}

func registerPluginTypeSession(id string, entry *pluginTypeSession) {
	entry.ctx, entry.cancel = context.WithCancel(context.Background())
	pluginTypeSessions.Lock()
	pluginTypeSessions.byID[id] = entry
	pluginTypeSessions.Unlock()
}

// QueryEslintPluginTypes only admits a currently leased session. Teardown
// cancels and joins reads, so no query observes a retired compiler generation.
func QueryEslintPluginTypes(ctx context.Context, req EslintPluginTypeRequest) (res *EslintPluginTypeResult, err error) {
	pluginTypeSessions.RLock()
	entry := pluginTypeSessions.byID[req.Session]
	if entry != nil {
		entry.mu.RLock()
	}
	pluginTypeSessions.RUnlock()
	if entry == nil {
		return nil, ErrPluginTypeSessionClosed
	}
	defer entry.mu.RUnlock()
	if entry.ctx.Err() != nil {
		return nil, ErrPluginTypeSessionClosed
	}
	queryCtx, cleanup := entry.acquireQueryContext(ctx, false)
	defer func() {
		if abortErr := queryAbortErr(queryCtx, entry); abortErr != nil {
			res = nil
			err = abortErr
		}
		if cleanup != nil {
			cleanup()
		}
	}()
	if abortErr := queryAbortErr(queryCtx, entry); abortErr != nil {
		return nil, abortErr
	}
	if req.Generation != entry.generation {
		return nil, errors.New("foreign type service query generation")
	}
	result := &EslintPluginTypeResult{}
	if req.Open || req.Projection != nil {
		if req.Source != nil || len(req.Queries) != 0 {
			return nil, errors.New("type service open and projection cannot include queries or source")
		}
		var (
			target    pluginTypeTarget
			hasTarget bool
		)
		if req.Projection != nil {
			target, hasTarget = entry.targets[*req.Projection]
			if !hasTarget {
				if entry.syntaxOnly {
					return nil, errors.New("foreign syntax projection target")
				}
				return nil, errors.New("source is not eligible for typed projection")
			}
		}
		if req.Open {
			var descriptor typeservice.Descriptor
			if entry.syntaxOnly && hasTarget {
				descriptor, err = entry.session.SyntaxDescriptorForFile(*req.Projection)
			} else {
				descriptor, err = entry.descriptor()
			}
			if err != nil {
				return nil, err
			}
			result.Descriptor = &descriptor
		}
		if req.Projection != nil {
			sf := target.file
			if sf == nil {
				sf, err = entry.session.Source(req.Generation, *req.Projection)
				if err != nil {
					return nil, err
				}
				if sf == nil {
					return nil, errors.New("foreign syntax projection target")
				}
			}
			tree, table, encErr := encoder.EncodeSourceFile(sf)
			if encErr != nil {
				return nil, encErr
			}
			builder := estreeBuilderPool.Get().(*estree.Builder) //nolint:forcetypeassert // Private pool stores only *estree.Builder.
			origins, projErr := func() (estree.OriginTables, error) {
				defer func() {
					builder.Reset()
					estreeBuilderPool.Put(builder)
				}()
				return builder.ProjectOrigins(queryCtx, sf, estree.Options{
					SourceType: target.sourceType,
					TSESTree:   !entry.syntaxOnly,
				}, table)
			}()
			if projErr != nil {
				return nil, projErr
			}
			result.Projection = &EslintPluginTypeProjection{
				EslintPluginTypeProjectionMeta: EslintPluginTypeProjectionMeta{OriginTables: origins},
				Tree:                           tree,
			}
		}
		return result, nil
	}
	if req.Source != nil {
		if len(req.Queries) != 0 {
			return nil, errors.New("type service request must select queries or source")
		}
		file, srcErr := entry.session.Source(req.Generation, tspath.NormalizePath(*req.Source))
		if srcErr != nil {
			return nil, srcErr
		}
		if file != nil && req.MetadataOnly {
			result.Source = &EslintPluginTypeSource{
				FileName:        file.FileName().AsString(),
				Path:            string(file.PathKey()),
				LanguageVersion: typeservice.SourceLanguageVersion(file),
			}
		} else if file != nil {
			tree, _, encErr := encoder.EncodeSourceFile(file)
			if encErr != nil {
				return nil, encErr
			}
			result.Source = &EslintPluginTypeSource{
				FileName:        file.FileName().AsString(),
				Path:            string(file.PathKey()),
				LanguageVersion: typeservice.SourceLanguageVersion(file),
				Tree:            tree,
			}
		}
		return result, nil
	}
	if len(req.Queries) == 0 {
		return nil, errors.New("type service query batch is empty")
	}
	packets, batchErr := entry.session.QueryBatch(queryCtx, req.Queries)
	if batchErr != nil {
		return nil, batchErr
	}
	result.Packets = packets
	return result, nil
}

func queryAbortErr(queryCtx context.Context, entry *pluginTypeSession) error {
	if entry.ctx.Err() != nil {
		return ErrPluginTypeSessionClosed
	}
	if queryCtx.Err() != nil {
		return context.Cause(queryCtx)
	}
	return nil
}

// Sync RPC status codes matching internal/ipc.SyncStatus*.
const (
	EslintPluginSyncStatusOK        uint32 = 0
	EslintPluginSyncStatusClosed    uint32 = 1
	EslintPluginSyncStatusCancelled uint32 = 2
	EslintPluginSyncStatusError     uint32 = 3
)

// EslintPluginSyncRequest is one binary shared-memory type-service query from a
// worker slot.
type EslintPluginSyncRequest struct {
	Slot        int
	ReqSeq      uint32
	WorkerEpoch uint32
	Payload     []byte
	IsCancelled func() bool
}

// EslintPluginSyncReply delivers the outcome for one worker slot.
type EslintPluginSyncReply func(slot int, reqSeq uint32, status uint32, body []byte)

// QueryEslintPluginTypesBatch serves a batch of binary shared-memory type
// service queries, grouping by session and dispatching distinct sessions
// concurrently while preserving exact session lifecycle and error semantics.
func QueryEslintPluginTypesBatch(ctx context.Context, reqs []EslintPluginSyncRequest, reply EslintPluginSyncReply) {
	if len(reqs) == 0 {
		return
	}
	type decodedItem struct {
		raw     EslintPluginSyncRequest
		decoded typeservice.DecodedBinaryQuery
	}
	const batchStackCap = 16
	var groups map[string][]decodedItem
	var firstSession string
	var firstGroupBuf [batchStackCap]decodedItem
	firstGroup := firstGroupBuf[:0]

	for _, req := range reqs {
		if req.IsCancelled != nil && req.IsCancelled() {
			reply(req.Slot, req.ReqSeq, EslintPluginSyncStatusCancelled, nil)
			continue
		}
		decoded, err := typeservice.DecodeBinaryQuery(req.Payload)
		if err != nil {
			reply(req.Slot, req.ReqSeq, EslintPluginSyncStatusError, []byte(err.Error()))
			continue
		}
		item := decodedItem{raw: req, decoded: decoded}
		if firstSession == "" {
			firstSession = decoded.Session
			firstGroup = append(firstGroup, item)
		} else if groups == nil && decoded.Session == firstSession {
			firstGroup = append(firstGroup, item)
		} else {
			if groups == nil {
				groups = make(map[string][]decodedItem, 2)
				groups[firstSession] = slices.Clone(firstGroup)
				firstGroup = nil
			}
			groups[decoded.Session] = append(groups[decoded.Session], item)
		}
	}

	runGroup := func(sessionID string, items []decodedItem) {
		pluginTypeSessions.RLock()
		entry := pluginTypeSessions.byID[sessionID]
		if entry != nil {
			entry.mu.RLock()
		}
		pluginTypeSessions.RUnlock()
		if entry == nil {
			for _, item := range items {
				reply(item.raw.Slot, item.raw.ReqSeq, EslintPluginSyncStatusClosed, nil)
			}
			return
		}
		defer entry.mu.RUnlock()
		if entry.ctx.Err() != nil {
			for _, item := range items {
				reply(item.raw.Slot, item.raw.ReqSeq, EslintPluginSyncStatusClosed, nil)
			}
			return
		}
		queryCtx, cleanup := entry.acquireQueryContext(ctx, true)
		if cleanup != nil {
			defer cleanup()
		}

		if abortErr := queryAbortErr(queryCtx, entry); abortErr != nil {
			st := syncErrorStatus(abortErr)
			for _, item := range items {
				reply(item.raw.Slot, item.raw.ReqSeq, st, nil)
			}
			return
		}
		if entry.syntaxOnly {
			msg := []byte("semantic queries require a typed project")
			for _, item := range items {
				reply(item.raw.Slot, item.raw.ReqSeq, EslintPluginSyncStatusError, msg)
			}
			return
		}

		var slotQueriesBuf [batchStackCap]typeservice.SlotQuery
		var slotIndicesBuf [batchStackCap]int
		slotQueries := slotQueriesBuf[:0]
		slotIndices := slotIndicesBuf[:0]
		if len(items) > batchStackCap {
			slotQueries = make([]typeservice.SlotQuery, 0, len(items))
			slotIndices = make([]int, 0, len(items))
		}
		for idx, item := range items {
			if item.decoded.Generation != entry.generation {
				reply(item.raw.Slot, item.raw.ReqSeq, EslintPluginSyncStatusError, []byte("foreign type service query generation"))
				continue
			}
			slotQueries = append(slotQueries, typeservice.SlotQuery{
				Slot:        item.raw.Slot,
				WorkerEpoch: item.raw.WorkerEpoch,
				Query:       item.decoded.Query,
				FileIdx:     item.decoded.FileIdx,
				IsCancelled: item.raw.IsCancelled,
			})
			slotIndices = append(slotIndices, idx)
		}
		if len(slotQueries) == 0 {
			return
		}

		results := entry.session.QuerySlots(queryCtx, slotQueries)
		for j, res := range results {
			item := items[slotIndices[j]]
			if abortErr := queryAbortErr(queryCtx, entry); abortErr != nil {
				reply(item.raw.Slot, item.raw.ReqSeq, syncErrorStatus(abortErr), nil)
				continue
			}
			if res.Err != nil {
				st := syncErrorStatus(res.Err)
				if st == EslintPluginSyncStatusError {
					reply(item.raw.Slot, item.raw.ReqSeq, st, []byte(res.Err.Error()))
				} else {
					reply(item.raw.Slot, item.raw.ReqSeq, st, nil)
				}
				continue
			}
			reply(item.raw.Slot, item.raw.ReqSeq, EslintPluginSyncStatusOK, res.Packet)
		}
	}

	if groups == nil {
		if len(firstGroup) > 0 {
			runGroup(firstSession, firstGroup)
		}
		return
	}
	var wg sync.WaitGroup
	wg.Add(len(groups))
	for sessionID, items := range groups {
		sid, group := sessionID, items
		go func() {
			defer wg.Done()
			defer func() {
				if recovered := recover(); recovered != nil {
					msg := []byte(fmt.Sprintf("plugin type service panicked: %v", recovered))
					for _, item := range group {
						reply(item.raw.Slot, item.raw.ReqSeq, EslintPluginSyncStatusError, msg)
					}
				}
			}()
			runGroup(sid, group)
		}()
	}
	wg.Wait()
}

func syncErrorStatus(err error) uint32 {
	switch {
	case errors.Is(err, ErrPluginTypeSessionClosed), errors.Is(err, typeservice.ErrClosed):
		return EslintPluginSyncStatusClosed
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return EslintPluginSyncStatusCancelled
	default:
		return EslintPluginSyncStatusError
	}
}
