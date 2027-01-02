package budget

import (
	"math"
	"testing"

	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

func TestMaxConcurrentProgramsForResources(t *testing.T) {
	t.Parallel()

	const gib = uint64(1) << 30
	cases := []struct {
		name       string
		limit      sysmem.MemoryLimit
		gomaxprocs int
		want       int
	}{
		{"unresolved-constraint", sysmem.MemoryLimit{Bytes: 64 * gib, Known: true, UnresolvedConstraint: true}, 16, 2},
		{"4GiB-container", sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 16, 2},
		{"unknown-host", sysmem.MemoryLimit{}, 16, 4},
		{"8GiB-host", sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}, 16, 4},
		{"16GiB-workstation", sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 16, 4},
		{"32GiB-workstation", sysmem.MemoryLimit{Bytes: 32 * gib, Known: true}, 16, 5},
		{"64GiB-workstation", sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 16, 6},
		{"128GiB-server", sysmem.MemoryLimit{Bytes: 128 * gib, Known: true}, 16, 8},
		{"512GiB-server-cpu-cap", sysmem.MemoryLimit{Bytes: 512 * gib, Known: true}, 8, 8},
		{"512GiB-server-uncapped", sysmem.MemoryLimit{Bytes: 512 * gib, Known: true}, 32, 11},
	}
	for _, tc := range cases {
		if got := MaxConcurrentProgramsForResources(tc.limit, tc.gomaxprocs); got != tc.want {
			t.Errorf("MaxConcurrentProgramsForResources(%s, gomaxprocs=%d) = %d, want %d", tc.name, tc.gomaxprocs, got, tc.want)
		}
	}
}

func TestCheckerMemoryBudgetBytes(t *testing.T) {
	t.Parallel()

	const gib = uint64(1) << 30
	cases := []struct {
		name  string
		limit sysmem.MemoryLimit
		want  uint64
	}{
		{"unresolved-constraint", sysmem.MemoryLimit{Bytes: 64 * gib, Known: true, UnresolvedConstraint: true}, 1 * gib},
		{"4GiB-container", sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 1 * gib},
		{"unknown-host", sysmem.MemoryLimit{}, 2 * gib},
		{"8GiB-host", sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}, 2 * gib},
		{"16GiB-host", sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, uint64(float64(2*gib) * math.Cbrt(2))},
		{"64GiB-host", sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 4 * gib},
		{"512GiB-host", sysmem.MemoryLimit{Bytes: 512 * gib, Known: true}, 8 * gib},
	}
	for _, tc := range cases {
		if got := CheckerMemoryBudgetBytes(tc.limit); got != tc.want {
			t.Errorf("CheckerMemoryBudgetBytes(%s) = %d, want %d", tc.name, got, tc.want)
		}
	}
}
