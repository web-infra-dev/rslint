// Package loader assembles run-scoped rslint Programs from configured
// TypeScript projects and target-plan files. Backend selection and
// target-to-source binding stay private to this package; callers receive only
// the unified Program sequence and its lint projection.
package loader

import (
	"errors"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type sessionReuseState struct {
	projectPlan   *plannedProjectFallback
	metadataToken *byte
	inputs        *compilerInputs
}

func newSessionReuseState(view *programMetadataFS) *sessionReuseState {
	state := &sessionReuseState{}
	if view != nil {
		state.metadataToken = new(byte)
		state.inputs = new(compilerInputs)
		view.inputs = state.inputs
	}
	return state
}

// Session owns Program-construction services for one immutable CLI/API source
// generation, and optionally coordinates content-addressed AST and project-plan
// reuse across in-memory autofix overlay generations within a single request.
// Sessions are never shared between requests or with the LSP lifecycle.
type Session struct {
	context         *buildContext
	plannedFallback *plannedProjectFallback
	reuseState      *sessionReuseState
	validatedPlan   *plannedProjectFallback
}

func NewSession(fsys vfs.FS) *Session {
	if hostfs.IsNilFS(fsys) {
		return &Session{}
	}
	return &Session{context: newBuildContext(fsys)}
}

// NewReadThroughASTSession returns a fresh request-local Session backed by
// localFS with independent source snapshots and metadata caches, while reading
// unchanged parsed ASTs read-through from s's ParseCache without mutating or
// evicting s's cache entries.
func (s *Session) NewReadThroughASTSession(localFS vfs.FS) *Session {
	if hostfs.IsNilFS(localFS) {
		return &Session{}
	}
	if s == nil || s.context == nil || s.context.parseCache == nil {
		return NewSession(localFS)
	}
	return &Session{context: newReadThroughBuildContext(localFS, s.context.parseCache)}
}

// NewOverlaySession separates the initial overlay from its underlying base
// for later edits. NewSession treats the entire supplied view as immutable.
// Only transparent wrappers can identify an overlay on behalf of the reader.
func NewOverlaySession(fs vfs.FS) *Session {
	if hostfs.IsNilFS(fs) {
		return &Session{}
	}
	overlay, _ := hostfs.SourceSnapshotIdentity(fs).(*hostfs.OverlayVFS)
	return &Session{context: newOverlayBuildContext(fs, overlay, nil)}
}

// EnableASTReuse opts a request-scoped Session into cross-round AST and
// project-plan reuse for multi-round autofix. Callers must still invoke
// ReleaseBuildCache and InvalidateSourceSnapshots when the request finishes.
func (s *Session) EnableASTReuse() {
	if s != nil && s.context != nil && s.reuseState == nil {
		s.reuseState = newSessionReuseState(s.context.current.Load().metadata)
	}
}

// WithOverlay derives the base and the source reader from the same overlay.
// A nested overlay is itself a new base. Only explicitly transparent wrappers
// can share snapshots across views.
func (s *Session) WithOverlay(overlay *hostfs.OverlayVFS) *Session {
	if overlay == nil || s == nil || s.context == nil {
		return NewOverlaySession(overlay)
	}
	c := s.context
	c.request.mu.Lock()
	current := s.refreshSnapshotsLocked()
	base := hostfs.SourceSnapshotIdentity(overlay.BaseFS())
	state := s.reuseState
	if base == nil || base != hostfs.SourceSnapshotIdentity(current.baseFS()) {
		c.request.mu.Unlock()
		child := NewOverlaySession(overlay)
		if state != nil {
			child.EnableASTReuse()
		}
		return child
	}
	next := newOverlayBuildContext(overlay, overlay, c)
	parentProbe := current.probe
	view := next.current.Load()
	c.request.mu.Unlock()

	child := &Session{context: next}
	if state == nil {
		return child
	}
	plan := state.projectPlan
	planValid := plan == nil || (!plan.invalidatedByProbe(view.probe) && plan.validFor(parentProbe))
	if !planValid || view.probe.addsNewFileOrPackageJSON() || parentProbe.addsNewFileOrPackageJSON() {
		child.EnableASTReuse()
		return child
	}
	child.reuseState = state
	child.validatedPlan = plan
	if view.metadata != nil {
		view.metadata.inputs = state.inputs
		view.metadata.viewID = new(byte)
	}
	return child
}

func (s *Session) reuseASTsEnabled() bool {
	return s != nil && s.reuseState != nil
}

func (s *Session) wrapCompilerProgramsWithSharedFSCache(
	programs []*compiler.Program,
	expectedGen *sourceGeneration,
	sharedFSCache *lintprogram.SharedFSCache,
) []*lintprogram.Program {
	// A plan reuses its parsed command lines only across overlay generations
	// of the same immutable base. Package changes can affect resolution even
	// with identical syntax trees and an unchanged project plan.
	view := s.context.current.Load()
	var generation *byte
	if expectedGen == nil || (view == expectedGen && view.epoch == s.context.request.epoch.Load()) {
		if s.reuseASTsEnabled() && view.metadata != nil &&
			!view.probe.addsNewFileOrPackageJSON() && view.metadata.validateProjectInputs() {
			generation = s.reuseState.metadataToken
		}
	}
	return lintprogram.NewOwnedFromProjectPlanWithSharedFSCache(programs, generation, sharedFSCache)
}

func (s *Session) validate() error {
	if s == nil || s.context == nil || hostfs.IsNilFS(s.context.FS()) {
		return errors.New("program loader: invalid session")
	}
	return nil
}

func (s *Session) FS() vfs.FS {
	if view := s.refreshSnapshots(); view != nil {
		return view.fs()
	}
	return nil
}

// SnapshotReader binds a local rebuild to the original source view.
func (s *Session) SnapshotReader() func(string) (string, bool) {
	if view := s.refreshSnapshots(); view != nil {
		return view.snapshotReader()
	}
	return func(string) (string, bool) { return "", false }
}

func (s *Session) ReadSnapshotFile(path string) (string, bool) {
	return s.SnapshotReader()(path)
}

// InvalidateSourceSnapshots advances all sessions sharing a source generation.
// Other views rotate lazily on their next read or build.
func (s *Session) InvalidateSourceSnapshots() {
	if s == nil || s.context == nil {
		return
	}
	c := s.context
	c.request.mu.Lock()
	defer c.request.mu.Unlock()
	c.request.epoch.Add(1)
	s.refreshSnapshotsLocked()
}

func (s *Session) refreshSnapshots() *sourceGeneration {
	if s == nil || s.context == nil {
		return nil
	}
	c := s.context
	if view := c.current.Load(); view.epoch == c.request.epoch.Load() {
		return view
	}
	c.request.mu.Lock()
	defer c.request.mu.Unlock()
	return s.refreshSnapshotsLocked()
}

func (s *Session) refreshSnapshotsLocked() *sourceGeneration {
	c := s.context
	previous := c.current.Load()
	if previous.epoch == c.request.epoch.Load() {
		return previous
	}
	next := c.nextGeneration(previous)
	s.plannedFallback = nil
	s.validatedPlan = nil
	if s.reuseState != nil {
		s.reuseState = newSessionReuseState(next.metadata)
	}
	// A retained Program may observe the new view as soon as it is published.
	c.current.Store(next)
	previous.sources.InvalidateSourceSnapshots()
	return next
}

// ReleaseBuildCache ends an AST reuse window after all construction and target
// binding have joined. It drops only construction references, never published
// Programs, their sources, or the Session's source/metadata snapshots.
//
// Reusing the Session remains supported: later builds repopulate the AST index
// from the same frozen text, or from a new source generation after explicit
// invalidation. Callers that want AST reuse across builds simply keep the cache.
// Like construction itself, this method must not overlap another Session build.
func (s *Session) ReleaseBuildCache() {
	if s == nil {
		return
	}
	s.plannedFallback = nil
	s.validatedPlan = nil
	if s.reuseState != nil {
		s.reuseState.projectPlan = nil
	}
	if s.context == nil {
		return
	}
	s.context.setWeakASTs(false)
	s.context.retainOnlySourceFiles(nil)
}

func (s *Session) retainCompilerPrograms(current []*compiler.Program) {
	if s == nil || s.context == nil {
		return
	}
	s.context.retainOnlySourceFiles(current)
}

func (s *Session) retainPrograms(current []*lintprogram.Program) {
	if s == nil || s.context == nil {
		return
	}
	groups := make([][]*ast.SourceFile, 0, len(current))
	for _, prog := range current {
		if prog != nil {
			groups = append(groups, prog.SourceFiles())
		}
	}
	s.context.retainOnlyFileGroups(groups)
}
