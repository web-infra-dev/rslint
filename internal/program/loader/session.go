// Package loader assembles run-scoped rslint Programs from configured
// TypeScript projects and target-plan files. Backend selection and
// target-to-source binding stay private to this package; callers receive only
// the unified Program sequence and its lint projection.
package loader

import (
	"errors"
	"reflect"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type sessionReuseState struct {
	projectPlan *plannedProjectFallback
}

// Session owns Program-construction services for one immutable CLI/API source
// generation, and optionally coordinates content-addressed AST and project-plan
// reuse across in-memory autofix overlay generations within a single request.
// Sessions are never shared between requests or with the LSP lifecycle.
type Session struct {
	context         *buildContext
	plannedFallback *plannedProjectFallback
	reuseState      *sessionReuseState
}

func NewSession(fsys vfs.FS) *Session {
	if isNilFS(fsys) {
		return &Session{}
	}
	return &Session{context: newBuildContext(fsys)}
}

// NewOverlaySession creates a request-root Session whose initial source view is
// already backed by an OverlayVFS (for example API requests with fileContents),
// keeping overlay reads isolated from the underlying immutable disk snapshot
// generation so subsequent autofix rounds can share disk snapshots safely.
func NewOverlaySession(fsys vfs.FS, overlay *utils.OverlayVFS) *Session {
	if isNilFS(fsys) {
		return &Session{}
	}
	if overlay == nil {
		return NewSession(fsys)
	}
	return &Session{context: newOverlayBuildContext(fsys, overlay, nil)}
}

// EnableASTReuse opts a request-scoped Session into cross-round AST and
// project-plan reuse for multi-round autofix. Callers must still invoke
// ReleaseBuildCache and InvalidateSourceSnapshots when the request finishes.
func (s *Session) EnableASTReuse() {
	if s != nil && s.context != nil && s.reuseState == nil {
		s.reuseState = &sessionReuseState{}
	}
}

// WithOverlay creates a generation-local Session for fsys/overlay that shares
// s's content-addressed ParseCache, immutable base disk source snapshots, and
// (when overlay does not touch any read/registered config or add new files)
// config/metadata and project-plan caches.
func (s *Session) WithOverlay(fsys vfs.FS, overlay *utils.OverlayVFS) *Session {
	if isNilFS(fsys) {
		return &Session{}
	}
	if s == nil || s.context == nil {
		return NewOverlaySession(fsys, overlay)
	}
	nextContext := newOverlayBuildContext(fsys, overlay, s.context)
	var reuseState *sessionReuseState
	if s.reuseState != nil {
		planValid := s.reuseState.projectPlan == nil ||
			(!s.reuseState.projectPlan.invalidatedByOverlay(overlay) &&
				!s.reuseState.projectPlan.invalidatedByOverlay(s.context.current.Load().overlay()))
		if planValid && !overlayAddsNewFileOrPackageJSON(overlay) && !overlayAddsNewFileOrPackageJSON(s.context.current.Load().overlay()) {
			reuseState = s.reuseState
		} else {
			reuseState = &sessionReuseState{}
		}
	}
	return &Session{
		context:    nextContext,
		reuseState: reuseState,
	}
}

func (s *Session) reuseASTsEnabled() bool {
	return s != nil && s.reuseState != nil
}

func isNilFS(fsys vfs.FS) bool {
	if fsys == nil {
		return true
	}
	value := reflect.ValueOf(fsys)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

func (s *Session) validate() error {
	if s == nil || s.context == nil || isNilFS(s.context.FS()) {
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
		return view.read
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
	c.request.epoch++
	s.refreshSnapshotsLocked()
}

func (s *Session) refreshSnapshots() *sourceGeneration {
	if s == nil || s.context == nil {
		return nil
	}
	c := s.context
	c.request.mu.Lock()
	defer c.request.mu.Unlock()
	return s.refreshSnapshotsLocked()
}

func (s *Session) refreshSnapshotsLocked() *sourceGeneration {
	c := s.context
	previous := c.current.Load()
	if previous.epoch == c.request.epoch {
		return previous
	}
	c.rotateSources()
	s.plannedFallback = nil

	if s.reuseState != nil {
		s.reuseState = &sessionReuseState{}
	}
	return c.current.Load()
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
