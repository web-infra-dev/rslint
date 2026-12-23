// Package loader adapts request-scoped Program loads to lint generations.
// Program construction and lint scheduling remain in their owning packages.
package loader

import (
	"context"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/linter"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	programLoader "github.com/web-infra-dev/rslint/internal/program/loader"
)

// ReleaseSnapshotsWhenComplete wraps request-scoped loads so a one-shot CLI or
// API Session drops its raw source-text snapshots once the final planned unit
// finishes loading, without altering Session.PlanLoads's reusable snapshot contract.
func ReleaseSnapshotsWhenComplete(
	loads []programLoader.ProgramLoad,
	session *programLoader.Session,
) {
	if len(loads) == 0 || session == nil {
		return
	}
	var remaining atomic.Int32
	remaining.Store(int32(len(loads)))
	for index := range loads {
		loadFn := loads[index].Load
		loads[index].Load = func() (programLoader.LoadResult, error) {
			defer func() {
				if remaining.Add(-1) == 0 {
					session.InvalidateSourceSnapshots()
				}
			}()
			return loadFn()
		}
	}
}

// GenerationLoads preserves deferred loading and projects each loaded binding
// through the entry point's generation adapter. Request-owned Programs do not
// carry a producer lease, so successful acquisition returns no ReleaseFunc.
func GenerationLoads(
	loads []programLoader.ProgramLoad,
	fsys vfs.FS,
	generation func(programLoader.LoadResult, vfs.FS) linter.Generation,
) []linter.GenerationLoad {
	result := make([]linter.GenerationLoad, len(loads))
	for index, load := range loads {
		checkers := 0
		if load.CheckerCount > 0 {
			checkers = load.CheckerCount
		} else if load.Options != nil {
			checkers = 4 // Preserve the compiler's default pool, including zero-target Programs.
			if load.Options.Checkers != nil {
				checkers = lintprogram.PlannedCheckerCountUpperBound(false, 0, load.Options)
			}
		}
		result[index] = linter.GenerationLoad{
			TargetCount:   load.TargetCount,
			RootFileCount: load.RootFileCount,
			CheckerCount:  checkers,
			ThinRoot:      load.ThinRoot,
			Acquire: func(ctx context.Context) (linter.Generation, linter.ReleaseFunc, error) {
				if err := ctx.Err(); err != nil {
					return linter.Generation{}, nil, err
				}
				binding, err := load.Load()
				if err != nil {
					return linter.Generation{}, nil, err
				}
				return generation(binding, fsys), nil, nil
			},
		}
	}
	return result
}
