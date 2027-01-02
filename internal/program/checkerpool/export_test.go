package checkerpool

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

func HasInitializedReclaimableCheckersForTest(t *testing.T, raw *compiler.Program) bool {
	t.Helper()
	if raw == nil {
		t.Fatal("expected non-nil *compiler.Program")
	}
	pool, ok := raw.GetCheckerPool().(*reclaimableCheckerPool)
	if !ok || pool == nil {
		t.Fatalf("expected *reclaimableCheckerPool, got %T", raw.GetCheckerPool())
	}
	return pool.view.Load() != nil
}

// MaterializedReclaimableCheckerCountForTest returns the number of checker
// slots in raw's reclaimableCheckerPool that currently hold a live
// *checker.Checker instance without materializing any uninitialized slots.
func MaterializedReclaimableCheckerCountForTest(t *testing.T, raw *compiler.Program) int {
	t.Helper()
	if raw == nil {
		t.Fatal("expected non-nil *compiler.Program")
	}
	pool, ok := raw.GetCheckerPool().(*reclaimableCheckerPool)
	if !ok || pool == nil {
		t.Fatalf("expected *reclaimableCheckerPool, got %T", raw.GetCheckerPool())
	}
	v := pool.view.Load()
	if v == nil {
		return 0
	}
	count := 0
	for _, slot := range v.slots {
		slot.mu.Lock()
		if slot.checker != nil {
			count++
		}
		slot.mu.Unlock()
	}
	return count
}

// SetCheckerPoolMemoryLimitForTest pins checkerPoolMemoryLimit for the duration
// of t so tests exercising auto-sizing or multi-checker LPT partitioning stay
// deterministic under constrained GOMEMLIMIT environments.
func SetCheckerPoolMemoryLimitForTest(t *testing.T, limit sysmem.MemoryLimit) {
	t.Helper()
	prev := checkerPoolMemoryLimit
	checkerPoolMemoryLimit = func() sysmem.MemoryLimit { return limit }
	t.Cleanup(func() { checkerPoolMemoryLimit = prev })
}
