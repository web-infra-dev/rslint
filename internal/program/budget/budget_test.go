package budget

import (
	"math"
	"testing"

	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

func TestEffectiveMemoryBytes(t *testing.T) {
	t.Parallel()

	const gib = uint64(1) << 30
	cases := []struct {
		name  string
		limit sysmem.MemoryLimit
		want  uint64
	}{
		{"unresolved-64GiB", sysmem.MemoryLimit{Bytes: 64 * gib, Known: true, UnresolvedConstraint: true}, ConstrainedMemoryBytes},
		{"unresolved-2GiB", sysmem.MemoryLimit{Bytes: 2 * gib, Known: true, UnresolvedConstraint: true}, 2 * gib},
		{"unresolved-zero-known", sysmem.MemoryLimit{Bytes: 0, Known: true, UnresolvedConstraint: true}, ConstrainedMemoryBytes},
		{"unresolved-unknown", sysmem.MemoryLimit{UnresolvedConstraint: true}, ConstrainedMemoryBytes},
		{"2GiB", sysmem.MemoryLimit{Bytes: 2 * gib, Known: true}, 2 * gib},
		{"4GiB", sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 4 * gib},
		{"8GiB", sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}, 8 * gib},
		{"64GiB", sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 64 * gib},
		{"zero-known", sysmem.MemoryLimit{Bytes: 0, Known: true}, ConstrainedMemoryBytes},
		{"unknown", sysmem.MemoryLimit{}, DefaultMemoryBytes},
	}
	for _, tc := range cases {
		if got := EffectiveMemoryBytes(tc.limit); got != tc.want {
			t.Errorf("EffectiveMemoryBytes(%s) = %d, want %d", tc.name, got, tc.want)
		}
	}
}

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
		{"unresolved-2GiB", sysmem.MemoryLimit{Bytes: 2 * gib, Known: true, UnresolvedConstraint: true}, 8, 2},
		{"zero-known", sysmem.MemoryLimit{Bytes: 0, Known: true}, 8, 2},
		{"2GiB", sysmem.MemoryLimit{Bytes: 2 * gib, Known: true}, 8, 2},
		{"4GiB-container", sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 16, 2},
		{"4GiB-0CPU", sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 0, 1},
		{"4GiB-1CPU", sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 1, 1},
		{"unknown-host", sysmem.MemoryLimit{}, 16, 4},
		{"unknown-negCPU", sysmem.MemoryLimit{}, -2, 1},
		{"8GiB-host", sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}, 16, 4},
		{"8GiB-1CPU", sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}, 1, 1},
		{"12GiB-8CPU", sysmem.MemoryLimit{Bytes: 12 * gib, Known: true}, 8, 4},
		{"16GiB-2CPU", sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 2, 2},
		{"16GiB-workstation", sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 16, 4},
		{"24GiB-12CPU", sysmem.MemoryLimit{Bytes: 24 * gib, Known: true}, 12, 5},
		{"32GiB-workstation", sysmem.MemoryLimit{Bytes: 32 * gib, Known: true}, 16, 5},
		{"48GiB-18CPU", sysmem.MemoryLimit{Bytes: 48 * gib, Known: true}, 18, 6},
		{"64GiB-workstation", sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 16, 6},
		{"64GiB-0CPU", sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 0, 1},
		{"64GiB-1CPU", sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 1, 1},
		{"128GiB-server", sysmem.MemoryLimit{Bytes: 128 * gib, Known: true}, 16, 8},
		{"512GiB-server-cpu-cap", sysmem.MemoryLimit{Bytes: 512 * gib, Known: true}, 8, 8},
		{"512GiB-server-uncapped", sysmem.MemoryLimit{Bytes: 512 * gib, Known: true}, 32, 11},
		{"maxUint64-32CPU", sysmem.MemoryLimit{Bytes: math.MaxUint64, Known: true}, 32, 32},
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
		{"2GiB", sysmem.MemoryLimit{Bytes: 2 * gib, Known: true}, 512 << 20},
		{"4GiB-container", sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 1 * gib},
		{"zero-known", sysmem.MemoryLimit{Bytes: 0, Known: true}, 1 * gib},
		{"unresolved-constraint", sysmem.MemoryLimit{Bytes: 64 * gib, Known: true, UnresolvedConstraint: true}, 1 * gib},
		{"unresolved-2GiB", sysmem.MemoryLimit{Bytes: 2 * gib, Known: true, UnresolvedConstraint: true}, 512 << 20},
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
