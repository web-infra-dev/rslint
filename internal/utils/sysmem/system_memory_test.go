// cspell:ignore cgroup cgroupfs cgroupv cpuacct devtmpfs gomemlimit kubepods mountinfo mountpoint noatime nodev noexec nosuid pids procfs readlink relatime statfs tmpfs

package sysmem

import (
	"io/fs"
	"math"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
)

func TestEffectiveMemoryLimit(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })

	sample := EffectiveMemoryLimit()
	softLimit, hasSoft := currentGoMemoryLimit()
	switch runtime.GOOS {
	case "darwin", "linux", "windows":
		total, ok := hostPhysicalMemoryBytes()
		if !ok || total == 0 {
			t.Fatalf("hostPhysicalMemoryBytes() on %s = (%d, %v), want (> 0, true)", runtime.GOOS, total, ok)
		}
		if !sample.Known || sample.Bytes > total {
			t.Fatalf("EffectiveMemoryLimit() on %s = %+v, want Known=true and Bytes <= %d", runtime.GOOS, sample, total)
		}
	}
	if hasSoft && (!sample.Known || sample.Bytes > softLimit) {
		t.Fatalf("EffectiveMemoryLimit() with GOMEMLIMIT=%d = %+v, want Bytes <= %d", softLimit, sample, softLimit)
	}

	debug.SetMemoryLimit(64 << 20)
	got64 := EffectiveMemoryLimit()
	soft64, ok64 := currentGoMemoryLimit()
	if !ok64 || soft64 != 64<<20 || !got64.Known || got64.Bytes > 64<<20 {
		t.Fatalf("EffectiveMemoryLimit() after SetMemoryLimit(64 MiB) = %+v (soft=%d, ok=%v), want soft=64 MiB and Bytes <= 64 MiB",
			got64, soft64, ok64)
	}

	debug.SetMemoryLimit(0)
	got0 := EffectiveMemoryLimit()
	soft0, ok0 := currentGoMemoryLimit()
	if !ok0 || soft0 != 0 || !got0.Known || got0.Bytes != 0 {
		t.Fatalf("EffectiveMemoryLimit() after SetMemoryLimit(0) = %+v (soft=%d, ok=%v), want Bytes == 0",
			got0, soft0, ok0)
	}
}

func TestResolveEffectiveMemoryLimitDynamicAndZeroSoftLimit(t *testing.T) {
	none := func() (uint64, bool) { return 0, false }
	noDyn := func() (uint64, bool, bool) { return 0, false, false }
	phys64 := func() (uint64, bool) { return 64 << 30, true }

	if got := resolveEffectiveMemoryLimit(phys64, noDyn, none); !got.Known || got.Bytes != 64<<30 || got.UnresolvedConstraint {
		t.Fatalf("unbounded GOMEMLIMIT with 64 GiB physical = %+v, want {Bytes:%d Known:true}", got, uint64(64<<30))
	}
	if got := resolveEffectiveMemoryLimit(none, noDyn, none); got.Known || got.Bytes != 0 || got.UnresolvedConstraint {
		t.Fatalf("unbounded GOMEMLIMIT with unknown platform = %+v, want zero MemoryLimit", got)
	}

	// Dynamic container quota lowered from 8 GiB to 2 GiB without restarting process.
	quota := uint64(8 << 30)
	dyn := func() (uint64, bool, bool) { return quota, true, false }
	if got := resolveEffectiveMemoryLimit(phys64, dyn, none); !got.Known || got.Bytes != 8<<30 {
		t.Fatalf("initial 8 GiB dynamic quota = %+v, want 8 GiB", got)
	}
	quota = 2 << 30
	if got := resolveEffectiveMemoryLimit(phys64, dyn, none); !got.Known || got.Bytes != 2<<30 {
		t.Fatalf("lowered 2 GiB dynamic quota = %+v, want 2 GiB", got)
	}

	soft4 := func() (uint64, bool) { return 4 << 30, true }
	if got := resolveEffectiveMemoryLimit(phys64, noDyn, soft4); !got.Known || got.Bytes != 4<<30 {
		t.Fatalf("4 GiB GOMEMLIMIT with 64 GiB platform = %+v, want 4 GiB", got)
	}
	if got := resolveEffectiveMemoryLimit(phys64, dyn, soft4); !got.Known || got.Bytes != 2<<30 {
		t.Fatalf("4 GiB GOMEMLIMIT with 2 GiB cgroup = %+v, want 2 GiB", got)
	}

	// Explicit GOMEMLIMIT=0B returns {Bytes:0, Known:true} so constrained tier is selected even on 64 GiB hosts.
	soft0 := func() (uint64, bool) { return 0, true }
	if got := resolveEffectiveMemoryLimit(phys64, noDyn, soft0); !got.Known || got.Bytes != 0 {
		t.Fatalf("GOMEMLIMIT=0B on 64 GiB host = %+v, want {Bytes:0 Known:true}", got)
	}
	if got := resolveEffectiveMemoryLimit(none, noDyn, soft0); !got.Known || got.Bytes != 0 {
		t.Fatalf("GOMEMLIMIT=0B on unknown host = %+v, want {Bytes:0 Known:true}", got)
	}
}

func TestParseWindowsJobMemoryLimit(t *testing.T) {
	if got, ok := parseWindowsJobMemoryLimit(0, 2<<30, 4<<30); ok || got != 0 {
		t.Fatalf("no flags set = (%d, %v), want (0, false)", got, ok)
	}
	if got, ok := parseWindowsJobMemoryLimit(windowsJobLimitProcessMemory, 3<<30, 1<<30); !ok || got != 3<<30 {
		t.Fatalf("process limit only = (%d, %v), want (%d, true)", got, ok, uint64(3<<30))
	}
	if got, ok := parseWindowsJobMemoryLimit(windowsJobLimitJobMemory, 1<<30, 2<<30); !ok || got != 2<<30 {
		t.Fatalf("job limit only = (%d, %v), want (%d, true)", got, ok, uint64(2<<30))
	}
	both := uint32(windowsJobLimitProcessMemory | windowsJobLimitJobMemory)
	if got, ok := parseWindowsJobMemoryLimit(both, 4<<30, 2<<30); !ok || got != 2<<30 {
		t.Fatalf("both limits active = (%d, %v), want tighter (%d, true)", got, ok, uint64(2<<30))
	}
}

func TestWindowsSystemCommitLimitBytes(t *testing.T) {
	const mib = uint64(1) << 20
	cases := []struct {
		name             string
		commitLimitPages uint64
		pageSize         uint64
		want             uint64
		wantOK           bool
	}{
		{
			name:             "zero commit pages",
			commitLimitPages: 0,
			pageSize:         4096,
		},
		{
			name:             "zero page size",
			commitLimitPages: 2095104,
			pageSize:         0,
		},
		{
			name:             "normal 4 KiB pages",
			commitLimitPages: 2095104,
			pageSize:         4096,
			want:             8184 * mib,
			wantOK:           true,
		},
		{
			name:             "overflow rejected",
			commitLimitPages: math.MaxUint64,
			pageSize:         4096,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := windowsSystemCommitLimitBytes(tc.commitLimitPages, tc.pageSize)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("windowsSystemCommitLimitBytes(%d, %d) = (%d, %v), want (%d, %v)",
					tc.commitLimitPages, tc.pageSize, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestResolveWindowsContainerMemoryLimit(t *testing.T) {
	const (
		mib = uint64(1) << 20
		gib = uint64(1) << 30
	)
	cases := []struct {
		name               string
		processCommitLimit uint64
		systemCommitLimit  uint64
		jobLimit           uint64
		hasJobLimit        bool
		want               uint64
		wantOK             bool
	}{
		{
			name:               "standalone workstation with pagefile enabled",
			processCommitLimit: 48 * gib,
			systemCommitLimit:  48 * gib,
			wantOK:             false,
		},
		{
			name:               "standalone workstation with pagefile disabled (process commit equals system commit below 8192 MiB RAM)",
			processCommitLimit: 8184 * mib,
			systemCommitLimit:  8184 * mib,
			wantOK:             false,
		},
		{
			name:               "unavailable system commit limit skips fallback safely",
			processCommitLimit: 4096 * mib,
			systemCommitLimit:  0,
			wantOK:             false,
		},
		{
			name:               "nested restricted job object clamps process commit below system commit",
			processCommitLimit: 4096 * mib,
			systemCommitLimit:  8184 * mib,
			want:               4096 * mib,
			wantOK:             true,
		},
		{
			name:               "explicit immediate job limit honored directly when system commit is larger",
			processCommitLimit: 48 * gib,
			systemCommitLimit:  48 * gib,
			jobLimit:           4 * gib,
			hasJobLimit:        true,
			want:               4 * gib,
			wantOK:             true,
		},
		{
			name:               "explicit immediate job limit honored directly when system commit is unavailable",
			processCommitLimit: 2 * gib,
			systemCommitLimit:  0,
			jobLimit:           4 * gib,
			hasJobLimit:        true,
			want:               4 * gib,
			wantOK:             true,
		},
		{
			name:               "explicit immediate job limit honored directly on pagefile-disabled workstation",
			processCommitLimit: 8184 * mib,
			systemCommitLimit:  8184 * mib,
			jobLimit:           16 * gib,
			hasJobLimit:        true,
			want:               16 * gib,
			wantOK:             true,
		},
		{
			name:               "explicit immediate job limit tightened by outer nested job commit limit",
			processCommitLimit: 2 * gib,
			systemCommitLimit:  8 * gib,
			jobLimit:           4 * gib,
			hasJobLimit:        true,
			want:               2 * gib,
			wantOK:             true,
		},
		{
			name:   "unknown memory stats without job limit",
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := resolveWindowsContainerMemoryLimit(
				tc.processCommitLimit,
				tc.systemCommitLimit,
				tc.jobLimit,
				tc.hasJobLimit,
			)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("resolveWindowsContainerMemoryLimit(%d, %d, %d, %v) = (%d, %v), want (%d, %v)",
					tc.processCommitLimit, tc.systemCommitLimit, tc.jobLimit, tc.hasJobLimit, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func getAutoAppliedGoMemLimitForTest() int64 {
	goMemLimitMu.Lock()
	defer goMemLimitMu.Unlock()
	return autoAppliedGoMemLimit
}

func setAutoAppliedGoMemLimitForTest(limit int64) int64 {
	goMemLimitMu.Lock()
	defer goMemLimitMu.Unlock()
	prev := autoAppliedGoMemLimit
	autoAppliedGoMemLimit = limit
	return prev
}

func TestContainerMemoryLimitExcludesGoMemLimit(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	prevAuto := getAutoAppliedGoMemLimitForTest()
	t.Cleanup(func() {
		setAutoAppliedGoMemLimitForTest(prevAuto)
		debug.SetMemoryLimit(prev)
	})

	beforeBytes, beforeOK, beforeUnresolved := ContainerMemoryLimit()
	if runtime.GOOS == "darwin" && (beforeOK || beforeBytes != 0 || beforeUnresolved) {
		t.Fatalf("ContainerMemoryLimit() on darwin = (%d, %v, %v), want (0, false, false)",
			beforeBytes, beforeOK, beforeUnresolved)
	}

	debug.SetMemoryLimit(64 << 20)
	afterBytes, afterOK, afterUnresolved := ContainerMemoryLimit()
	if afterBytes != beforeBytes || afterOK != beforeOK || afterUnresolved != beforeUnresolved {
		t.Fatalf("ContainerMemoryLimit() changed after SetMemoryLimit(64 MiB): before=(%d, %v, %v) after=(%d, %v, %v)",
			beforeBytes, beforeOK, beforeUnresolved, afterBytes, afterOK, afterUnresolved)
	}
}

func TestComputeContainerGoMemoryLimit(t *testing.T) {
	const (
		mib = uint64(1) << 20
		gib = uint64(1) << 30
	)
	cases := []struct {
		name       string
		limit      uint64
		fraction   float64
		minReserve uint64
		maxReserve uint64
		floor      uint64
		want       int64
		wantOK     bool
	}{
		{
			name:       "zero limit is no-op",
			limit:      0,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
		},
		{
			name:       "limit below floor is no-op",
			limit:      128 * mib,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
		},
		{
			name:       "limit equal to floor is no-op",
			limit:      256 * mib,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
		},
		{
			name:       "limit slightly above floor clamps to floor below limit",
			limit:      384 * mib,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
			want:       int64(256 * mib),
			wantOK:     true,
		},
		{
			name:       "minReserve larger than limit avoids unsigned underflow and clamps to floor",
			limit:      300 * mib,
			fraction:   0.75,
			minReserve: 512 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
			want:       int64(256 * mib),
			wantOK:     true,
		},
		{
			name:       "512 MiB uses minReserve",
			limit:      512 * mib,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
			want:       int64(256 * mib),
			wantOK:     true,
		},
		{
			name:       "1 GiB uses exact 25 percent reserve",
			limit:      1 * gib,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
			want:       int64(768 * mib),
			wantOK:     true,
		},
		{
			name:       "2 GiB uses proportional 512 MiB reserve",
			limit:      2 * gib,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
			want:       int64(1536 * mib),
			wantOK:     true,
		},
		{
			name:       "4 GiB uses 1 GiB reserve",
			limit:      4 * gib,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
			want:       int64(3 * gib),
			wantOK:     true,
		},
		{
			name:       "5 GiB with 1 GiB maxReserve applies 4 GiB",
			limit:      5 * gib,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
			want:       int64(4 * gib),
			wantOK:     true,
		},
		{
			name:       "5 GiB with 2 GiB maxReserve applies 3.75 GiB",
			limit:      5 * gib,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 2 * gib,
			floor:      256 * mib,
			want:       int64(3840 * mib),
			wantOK:     true,
		},
		{
			name:       "8 GiB caps reserve at maxReserve",
			limit:      8 * gib,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
			want:       int64(7 * gib),
			wantOK:     true,
		},
		{
			name:       "invalid fraction zero",
			limit:      4 * gib,
			fraction:   0,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
		},
		{
			name:       "invalid fraction one",
			limit:      4 * gib,
			fraction:   1,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
		},
		{
			name:       "invalid fraction NaN",
			limit:      4 * gib,
			fraction:   math.NaN(),
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
		},
		{
			name:       "invalid fraction Inf",
			limit:      4 * gib,
			fraction:   math.Inf(1),
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
		},
		{
			name:       "invalid reserve bounds",
			limit:      4 * gib,
			fraction:   0.75,
			minReserve: 2 * gib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
		},
		{
			name:       "zero maxReserve yields no headroom",
			limit:      4 * gib,
			fraction:   0.75,
			minReserve: 0,
			maxReserve: 0,
			floor:      256 * mib,
		},
		{
			name:       "limit at MaxInt64 is rejected",
			limit:      math.MaxInt64,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
		},
		{
			name:       "limit at MaxUint64 is rejected",
			limit:      math.MaxUint64,
			fraction:   0.75,
			minReserve: 256 * mib,
			maxReserve: 1 * gib,
			floor:      256 * mib,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := computeContainerGoMemoryLimit(tc.limit, tc.fraction, tc.minReserve, tc.maxReserve, tc.floor)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("computeContainerGoMemoryLimit(%d, %v, %d, %d, %d) = (%d, %v), want (%d, %v)",
					tc.limit, tc.fraction, tc.minReserve, tc.maxReserve, tc.floor, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func resetGoMemoryLimitForTest(t *testing.T) {
	t.Helper()
	prevLimit := debug.SetMemoryLimit(-1)
	prevAuto := setAutoAppliedGoMemLimitForTest(0)
	debug.SetMemoryLimit(math.MaxInt64)
	t.Cleanup(func() {
		setAutoAppliedGoMemLimitForTest(prevAuto)
		debug.SetMemoryLimit(prevLimit)
	})
}

func TestApplyContainerGoMemoryLimit(t *testing.T) {
	const (
		mib = uint64(1) << 20
		gib = uint64(1) << 30
	)
	noEnv := func(string) (string, bool) { return "", false }
	phys64 := func() (uint64, bool) { return 64 * gib, true }

	t.Run("explicit GOMEMLIMIT env var is respected (no-op)", func(t *testing.T) {
		for _, envVal := range []string{"2GiB", "off", ""} {
			resetGoMemoryLimitForTest(t)
			probed := false
			applied, ok := applyContainerGoMemoryLimit(
				func(key string) (string, bool) {
					if key == "GOMEMLIMIT" {
						return envVal, true
					}
					return "", false
				},
				func() (uint64, bool, bool) {
					probed = true
					return 5 * gib, true, false
				},
				debug.SetMemoryLimit,
				0.75, 256*mib, 1*gib, 256*mib,
			)
			if ok || applied != 0 || probed {
				t.Fatalf("GOMEMLIMIT=%q: apply = (%d, %v), probed=%v, want (0, false), probed=false",
					envVal, applied, ok, probed)
			}
			if cur := debug.SetMemoryLimit(-1); cur != math.MaxInt64 {
				t.Fatalf("GOMEMLIMIT=%q: runtime limit = %d, want MaxInt64", envVal, cur)
			}
			if auto := getAutoAppliedGoMemLimitForTest(); auto != 0 {
				t.Fatalf("GOMEMLIMIT=%q: autoAppliedGoMemLimit = %d, want 0", envVal, auto)
			}
		}
	})

	t.Run("already-set debug.SetMemoryLimit is respected (no-op)", func(t *testing.T) {
		resetGoMemoryLimitForTest(t)
		debug.SetMemoryLimit(int64(2 * gib))

		probed := false
		applied, ok := applyContainerGoMemoryLimit(
			noEnv,
			func() (uint64, bool, bool) {
				probed = true
				return 5 * gib, true, false
			},
			debug.SetMemoryLimit,
			0.75, 256*mib, 1*gib, 256*mib,
		)
		if ok || applied != 0 || probed {
			t.Fatalf("already-set runtime limit: apply = (%d, %v), probed=%v, want (0, false), probed=false",
				applied, ok, probed)
		}
		if cur := debug.SetMemoryLimit(-1); cur != int64(2*gib) {
			t.Fatalf("runtime limit = %d, want 2 GiB", cur)
		}
		eff := resolveEffectiveMemoryLimit(
			phys64,
			func() (uint64, bool, bool) { return 5 * gib, true, false },
			currentGoMemoryLimit,
		)
		if !eff.Known || eff.Bytes != 2*gib {
			t.Fatalf("EffectiveMemoryLimit() with pre-set 2 GiB limit = %+v, want 2 GiB", eff)
		}
	})

	t.Run("non-container host is a no-op", func(t *testing.T) {
		resetGoMemoryLimitForTest(t)
		applied, ok := applyContainerGoMemoryLimit(
			noEnv,
			func() (uint64, bool, bool) { return 0, false, false },
			debug.SetMemoryLimit,
			0.75, 256*mib, 1*gib, 256*mib,
		)
		if ok || applied != 0 {
			t.Fatalf("non-container host: apply = (%d, %v), want (0, false)", applied, ok)
		}
		if cur := debug.SetMemoryLimit(-1); cur != math.MaxInt64 {
			t.Fatalf("non-container host: runtime limit = %d, want MaxInt64", cur)
		}
	})

	t.Run("unresolved without byte quota or quota at or below floor is a no-op", func(t *testing.T) {
		for _, quota := range []struct {
			bytes      uint64
			ok         bool
			unresolved bool
		}{
			{0, false, true},
			{0, true, false},
			{128 * mib, true, false},
			{256 * mib, true, false},
		} {
			resetGoMemoryLimitForTest(t)
			applied, ok := applyContainerGoMemoryLimit(
				noEnv,
				func() (uint64, bool, bool) { return quota.bytes, quota.ok, quota.unresolved },
				debug.SetMemoryLimit,
				0.75, 256*mib, 1*gib, 256*mib,
			)
			if ok || applied != 0 {
				t.Fatalf("quota=%+v: apply = (%d, %v), want (0, false)", quota, applied, ok)
			}
			if cur := debug.SetMemoryLimit(-1); cur != math.MaxInt64 {
				t.Fatalf("quota=%+v: runtime limit = %d, want MaxInt64", quota, cur)
			}
		}
	})

	t.Run("5 GiB container quota applies GOMEMLIMIT without double-discounting EffectiveMemoryLimit", func(t *testing.T) {
		dyn5GiB := func() (uint64, bool, bool) { return 5 * gib, true, false }

		// Case 1: CLI defaults (fraction=0.75, minReserve=256 MiB, maxReserve=1 GiB, floor=256 MiB)
		// set GOMEMLIMIT=4 GiB while EffectiveMemoryLimit still reports 5 GiB (above the <=4 GiB tier).
		resetGoMemoryLimitForTest(t)
		applied, ok := applyContainerGoMemoryLimit(
			noEnv,
			dyn5GiB,
			debug.SetMemoryLimit,
			0.75, 256*mib, 1*gib, 256*mib,
		)
		if !ok || applied != int64(4*gib) {
			t.Fatalf("5 GiB container (1 GiB maxReserve): apply = (%d, %v), want (%d, true)", applied, ok, int64(4*gib))
		}
		if cur := debug.SetMemoryLimit(-1); cur != int64(4*gib) {
			t.Fatalf("runtime limit = %d, want 4 GiB", cur)
		}
		if soft, hasSoft := currentGoMemoryLimit(); hasSoft || soft != 0 {
			t.Fatalf("currentGoMemoryLimit() for auto-applied limit = (%d, %v), want (0, false)", soft, hasSoft)
		}
		eff := resolveEffectiveMemoryLimit(phys64, dyn5GiB, currentGoMemoryLimit)
		if !eff.Known || eff.Bytes != 5*gib || eff.UnresolvedConstraint {
			t.Fatalf("EffectiveMemoryLimit() after auto-apply = %+v, want {Bytes:%d Known:true}", eff, 5*gib)
		}

		// Calling a second time is an idempotent no-op.
		if applied2, ok2 := applyContainerGoMemoryLimit(
			noEnv,
			dyn5GiB,
			debug.SetMemoryLimit,
			0.75, 256*mib, 1*gib, 256*mib,
		); ok2 || applied2 != 0 {
			t.Fatalf("second apply = (%d, %v), want (0, false)", applied2, ok2)
		}

		// Case 2: 2 GiB maxReserve applies 3.75 GiB while EffectiveMemoryLimit still reports 5 GiB.
		resetGoMemoryLimitForTest(t)
		applied375, ok375 := applyContainerGoMemoryLimit(
			noEnv,
			dyn5GiB,
			debug.SetMemoryLimit,
			0.75, 256*mib, 2*gib, 256*mib,
		)
		if !ok375 || applied375 != int64(3840*mib) {
			t.Fatalf("5 GiB container (2 GiB maxReserve): apply = (%d, %v), want (%d, true)",
				applied375, ok375, int64(3840*mib))
		}
		eff375 := resolveEffectiveMemoryLimit(phys64, dyn5GiB, currentGoMemoryLimit)
		if !eff375.Known || eff375.Bytes != 5*gib || eff375.UnresolvedConstraint {
			t.Fatalf("EffectiveMemoryLimit() after 3.75 GiB auto-apply = %+v, want {Bytes:%d Known:true}", eff375, 5*gib)
		}

		// Case 3: Unresolved cgroup with readable 8 GiB ceiling still applies 7 GiB and preserves UnresolvedConstraint.
		resetGoMemoryLimitForTest(t)
		dynUnresolved8 := func() (uint64, bool, bool) { return 8 * gib, true, true }
		applied8, ok8 := applyContainerGoMemoryLimit(
			noEnv,
			dynUnresolved8,
			debug.SetMemoryLimit,
			0.75, 256*mib, 1*gib, 256*mib,
		)
		if !ok8 || applied8 != int64(7*gib) {
			t.Fatalf("unresolved 8 GiB container: apply = (%d, %v), want (%d, true)", applied8, ok8, int64(7*gib))
		}
		eff8 := resolveEffectiveMemoryLimit(phys64, dynUnresolved8, currentGoMemoryLimit)
		if !eff8.Known || eff8.Bytes != 8*gib || !eff8.UnresolvedConstraint {
			t.Fatalf("EffectiveMemoryLimit() after unresolved 8 GiB auto-apply = %+v, want {Bytes:%d Known:true UnresolvedConstraint:true}", eff8, 8*gib)
		}
	})

	t.Run("subsequent custom debug.SetMemoryLimit overrides and is observed by EffectiveMemoryLimit", func(t *testing.T) {
		dyn5GiB := func() (uint64, bool, bool) { return 5 * gib, true, false }

		// Sequence 1: apply -> disable via math.MaxInt64 -> observe via
		// EffectiveMemoryLimit -> explicitly re-apply 4 GiB.
		// Observing the disabled state clears autoAppliedGoMemLimit so a later
		// explicit 4 GiB limit is honored instead of being ignored as auto-applied.
		resetGoMemoryLimitForTest(t)
		applied, ok := applyContainerGoMemoryLimit(
			noEnv,
			dyn5GiB,
			debug.SetMemoryLimit,
			0.75, 256*mib, 1*gib, 256*mib,
		)
		if !ok || applied != int64(4*gib) {
			t.Fatalf("initial apply = (%d, %v), want (%d, true)", applied, ok, int64(4*gib))
		}
		if eff := resolveEffectiveMemoryLimit(phys64, dyn5GiB, currentGoMemoryLimit); !eff.Known || eff.Bytes != 5*gib {
			t.Fatalf("EffectiveMemoryLimit() after auto-apply = %+v, want 5 GiB", eff)
		}

		debug.SetMemoryLimit(math.MaxInt64)
		if effDisabled := resolveEffectiveMemoryLimit(phys64, dyn5GiB, currentGoMemoryLimit); !effDisabled.Known || effDisabled.Bytes != 5*gib {
			t.Fatalf("EffectiveMemoryLimit() after disabling with MaxInt64 = %+v, want 5 GiB", effDisabled)
		}
		if auto := getAutoAppliedGoMemLimitForTest(); auto != 0 {
			t.Fatalf("autoAppliedGoMemLimit after disabling with MaxInt64 = %d, want 0", auto)
		}

		debug.SetMemoryLimit(int64(4 * gib))
		if effExplicit4 := resolveEffectiveMemoryLimit(phys64, dyn5GiB, currentGoMemoryLimit); !effExplicit4.Known || effExplicit4.Bytes != 4*gib {
			t.Fatalf("EffectiveMemoryLimit() after disable + explicit SetMemoryLimit(4 GiB) = %+v, want 4 GiB", effExplicit4)
		}

		// Sequence 2: apply -> override to 2 GiB -> explicitly set 4 GiB -> set 0.
		resetGoMemoryLimitForTest(t)
		applied, ok = applyContainerGoMemoryLimit(
			noEnv,
			dyn5GiB,
			debug.SetMemoryLimit,
			0.75, 256*mib, 1*gib, 256*mib,
		)
		if !ok || applied != int64(4*gib) {
			t.Fatalf("second initial apply = (%d, %v), want (%d, true)", applied, ok, int64(4*gib))
		}

		// Override with explicit 2 GiB limit: must be observed by EffectiveMemoryLimit.
		debug.SetMemoryLimit(int64(2 * gib))
		eff2 := resolveEffectiveMemoryLimit(phys64, dyn5GiB, currentGoMemoryLimit)
		if !eff2.Known || eff2.Bytes != 2*gib {
			t.Fatalf("EffectiveMemoryLimit() after custom SetMemoryLimit(2 GiB) = %+v, want 2 GiB", eff2)
		}

		// Once overridden, an explicit SetMemoryLimit back to 4 GiB is also observed.
		debug.SetMemoryLimit(int64(4 * gib))
		eff4 := resolveEffectiveMemoryLimit(phys64, dyn5GiB, currentGoMemoryLimit)
		if !eff4.Known || eff4.Bytes != 4*gib {
			t.Fatalf("EffectiveMemoryLimit() after explicit SetMemoryLimit(4 GiB) = %+v, want 4 GiB", eff4)
		}

		// Explicit SetMemoryLimit(0) is observed as {Bytes:0, Known:true}.
		debug.SetMemoryLimit(0)
		eff0 := resolveEffectiveMemoryLimit(phys64, dyn5GiB, currentGoMemoryLimit)
		if !eff0.Known || eff0.Bytes != 0 {
			t.Fatalf("EffectiveMemoryLimit() after explicit SetMemoryLimit(0) = %+v, want 0", eff0)
		}
	})

	t.Run("concurrent external SetMemoryLimit race restores caller limit", func(t *testing.T) {
		resetGoMemoryLimitForTest(t)
		const callerLimit = int64(1 * gib)
		current := int64(math.MaxInt64)
		calls := 0
		fakeSet := func(in int64) int64 {
			if in < 0 {
				return current
			}
			calls++
			if calls == 1 {
				// Simulate an external caller setting callerLimit before our write.
				current = in
				return callerLimit
			}
			prev := current
			current = in
			return prev
		}

		applied, ok := applyContainerGoMemoryLimit(
			noEnv,
			func() (uint64, bool, bool) { return 5 * gib, true, false },
			fakeSet,
			0.75, 256*mib, 1*gib, 256*mib,
		)
		if ok || applied != 0 {
			t.Fatalf("raced apply = (%d, %v), want (0, false)", applied, ok)
		}
		if current != callerLimit {
			t.Fatalf("restored limit = %d, want caller limit %d", current, callerLimit)
		}
		if auto := getAutoAppliedGoMemLimitForTest(); auto != 0 {
			t.Fatalf("autoAppliedGoMemLimit after race restore = %d, want 0", auto)
		}
	})

	t.Run("concurrent EffectiveMemoryLimit never observes double-discount", func(t *testing.T) {
		resetGoMemoryLimitForTest(t)
		dyn5GiB := func() (uint64, bool, bool) { return 5 * gib, true, false }

		stop := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan MemoryLimit, 1)
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
						eff := resolveEffectiveMemoryLimit(phys64, dyn5GiB, currentGoMemoryLimit)
						if !eff.Known || eff.Bytes != 5*gib {
							select {
							case errCh <- eff:
							default:
							}
							return
						}
					}
				}
			}()
		}

		applied, ok := applyContainerGoMemoryLimit(
			noEnv,
			dyn5GiB,
			debug.SetMemoryLimit,
			0.75, 256*mib, 1*gib, 256*mib,
		)
		close(stop)
		wg.Wait()

		if !ok || applied != int64(4*gib) {
			t.Fatalf("concurrent apply = (%d, %v), want (%d, true)", applied, ok, int64(4*gib))
		}
		select {
		case bad := <-errCh:
			t.Fatalf("concurrent EffectiveMemoryLimit() observed double-discount: %+v, want 5 GiB", bad)
		default:
		}
	})
}

func TestParseCgroupMemoryLimit(t *testing.T) {
	reader := func(files map[string]string) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) {
			if content, ok := files[p]; ok {
				return []byte(content), nil
			}
			return nil, fs.ErrNotExist
		}
	}
	noCgroupFS := func(string) bool { return false }

	t.Run("nonstandard cgroup v2 mountpoint and container mountRoot in mountinfo", func(t *testing.T) {
		fullMountinfo := "29 22 0:26 / /mnt/custom\\040cgroup2 rw,nosuid,nodev,noexec,relatime shared:4 - cgroup2 cgroup2 rw\n"
		files := map[string]string{
			"/mnt/custom cgroup2/sub/memory.max":  "max\n",
			"/mnt/custom cgroup2/sub/memory.high": "max\n",
			"/mnt/custom cgroup2/memory.max":      "2147483648\n",
			"/mnt/custom cgroup2/memory.high":     "max\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit(fullMountinfo, "0::/sub\n", reader(files), noCgroupFS)
		if !ok || got != 2147483648 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(nonstandard v2 full mount) = (%d, %v, %v), want (2147483648, true, false)", got, ok, unresolved)
		}

		// Subtree mount /docker/ctr1 leaves in-namespace ancestors / and /docker unmounted -> unresolved=true.
		partialMountinfo := "29 22 0:26 /docker/ctr1 /mnt/custom\\040cgroup2 rw,nosuid,nodev,noexec,relatime shared:4 - cgroup2 cgroup2 rw\n"
		gotPartial, okPartial, unresolvedPartial := parseCgroupMemoryLimit(partialMountinfo, "0::/docker/ctr1/sub\n", reader(files), noCgroupFS)
		if !okPartial || gotPartial != 2147483648 || !unresolvedPartial {
			t.Fatalf("parseCgroupMemoryLimit(nonstandard v2 partial mount) = (%d, %v, %v), want (2147483648, true, true)", gotPartial, okPartial, unresolvedPartial)
		}
	})

	t.Run("nonstandard cgroup v1 memory mountpoint in mountinfo", func(t *testing.T) {
		mountinfo := "31 24 0:28 / /var/run/cgroupv1/mem rw,noatime - cgroup cgroup rw,cpu,memory\n"
		files := map[string]string{
			"/var/run/cgroupv1/mem/memory.limit_in_bytes":         "9223372036854771712\n",
			"/var/run/cgroupv1/mem/pods/memory.limit_in_bytes":    "9223372036854771712\n",
			"/var/run/cgroupv1/mem/pods/p1/memory.limit_in_bytes": "1610612736\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "5:cpu,memory:/pods/p1\n", reader(files), noCgroupFS)
		if !ok || got != 1610612736 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(nonstandard v1 mount) = (%d, %v, %v), want (1610612736, true, false)", got, ok, unresolved)
		}
	})

	const stdV2Mountinfo = "36 22 0:26 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
	const stdV1Mountinfo = "31 24 0:28 / /sys/fs/cgroup/memory rw,noatime - cgroup cgroup rw,memory\n"

	t.Run("cgroup v2 walks ancestors past max leaf and honors tighter memory.high", func(t *testing.T) {
		files := map[string]string{
			"/sys/fs/cgroup/kubepods/pod1/ctr/memory.max":  "max\n",
			"/sys/fs/cgroup/kubepods/pod1/ctr/memory.high": "max\n",
			"/sys/fs/cgroup/kubepods/pod1/memory.max":      "4294967296\n",
			"/sys/fs/cgroup/kubepods/pod1/memory.high":     "3221225472\n",
			"/sys/fs/cgroup/kubepods/memory.max":           "max\n",
			"/sys/fs/cgroup/kubepods/memory.high":          "max\n",
			"/sys/fs/cgroup/memory.max":                    "max\n",
			"/sys/fs/cgroup/memory.high":                   "max\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit(stdV2Mountinfo, "0::/kubepods/pod1/ctr\n", reader(files), noCgroupFS)
		if !ok || got != 3221225472 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(v2 ancestor) = (%d, %v, %v), want (3221225472, true, false)", got, ok, unresolved)
		}
	})

	t.Run("cgroup v2 private namespace root path", func(t *testing.T) {
		files := map[string]string{
			"/sys/fs/cgroup/memory.max":  "2147483648\n",
			"/sys/fs/cgroup/memory.high": "max\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit(stdV2Mountinfo, "0::/\n", reader(files), noCgroupFS)
		if !ok || got != 2147483648 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(v2 root) = (%d, %v, %v), want (2147483648, true, false)", got, ok, unresolved)
		}
	})

	t.Run("cgroup v1 ignores PAGE_COUNTER_MAX and walks to bounded ancestor", func(t *testing.T) {
		files := map[string]string{
			"/sys/fs/cgroup/memory/docker/ctr/memory.limit_in_bytes": "9223372036854771712\n",
			"/sys/fs/cgroup/memory/docker/memory.limit_in_bytes":     "2147483648\n",
			"/sys/fs/cgroup/memory/memory.limit_in_bytes":            "9223372036854771712\n",
		}
		procCgroup := "8:cpu,cpuacct:/docker/ctr\n5:memory:/docker/ctr\n"
		got, ok, unresolved := parseCgroupMemoryLimit(stdV1Mountinfo, procCgroup, reader(files), noCgroupFS)
		if !ok || got != 2147483648 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(v1 ancestor) = (%d, %v, %v), want (2147483648, true, false)", got, ok, unresolved)
		}
	})

	t.Run("hybrid single-owner v1 memory ignores unrelated v2 hierarchy including unreadable v2 paths", func(t *testing.T) {
		mountinfo := "30 22 0:26 / /sys/fs/cgroup/unified rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n" +
			"31 22 0:27 / /sys/fs/cgroup/memory rw,nosuid,nodev,noexec,relatime - cgroup cgroup rw,memory\n"
		customReader := func(p string) ([]byte, error) {
			switch p {
			case "/sys/fs/cgroup/unified/system.slice/svc/memory.max",
				"/sys/fs/cgroup/unified/system.slice/svc/memory.high":
				return nil, fs.ErrPermission
			case "/sys/fs/cgroup/memory/pod1/ctr1/memory.limit_in_bytes":
				return []byte("9223372036854771712\n"), nil
			case "/sys/fs/cgroup/memory/pod1/ctr1/memory.stat":
				return []byte("hierarchical_memory_limit 8589934592\n"), nil
			default:
				return nil, fs.ErrNotExist
			}
		}
		procCgroup := "0::/system.slice/svc\n4:pids,memory:/pod1/ctr1\n"
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, procCgroup, customReader, noCgroupFS)
		if !ok || got != 8589934592 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(hybrid v1 owner) = (%d, %v, %v), want (8589934592, true, false)", got, ok, unresolved)
		}
	})

	t.Run("unbounded max and PAGE_COUNTER_MAX return false", func(t *testing.T) {
		files := map[string]string{
			"/sys/fs/cgroup/memory.max":                   "max\n",
			"/sys/fs/cgroup/memory.high":                  "max\n",
			"/sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712\n",
		}
		if got, ok, unresolved := parseCgroupMemoryLimit(stdV2Mountinfo, "0::/\n", reader(files), noCgroupFS); ok || got != 0 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(unbounded v2) = (%d, %v, %v), want (0, false, false)", got, ok, unresolved)
		}
		if got, ok, unresolved := parseCgroupMemoryLimit(stdV1Mountinfo, "0::/\n3:memory:/\n", reader(files), noCgroupFS); ok || got != 0 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(unbounded v1) = (%d, %v, %v), want (0, false, false)", got, ok, unresolved)
		}
	})

	t.Run("empty mountinfo fallback records readable ceiling while marking known membership unresolved", func(t *testing.T) {
		files := map[string]string{
			"/sys/fs/cgroup/memory.max": "6442450944\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit("", "", reader(files), noCgroupFS)
		if !ok || got != 6442450944 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(fallback without membership) = (%d, %v, %v), want (6442450944, true, false)", got, ok, unresolved)
		}
		// When cgroup membership is known (e.g. 0::/child/leaf) and mountinfo is empty,
		// missing standard-path controls must NOT be treated as resolved unbounded host RAM.
		gotEmpty, okEmpty, unresolvedEmpty := parseCgroupMemoryLimit("", "0::/child/leaf\n", reader(nil), noCgroupFS)
		if okEmpty || gotEmpty != 0 || !unresolvedEmpty {
			t.Fatalf("parseCgroupMemoryLimit(empty mountinfo + 0::/child/leaf without /sys/fs/cgroup) = (%d, %v, %v), want (0, false, true)", gotEmpty, okEmpty, unresolvedEmpty)
		}
		leafAtRoot := map[string]string{"/sys/fs/cgroup/memory.max": "8589934592\n"}
		gotLeaf, okLeaf, unresolvedLeaf := parseCgroupMemoryLimit("", "0::/child/leaf\n", reader(leafAtRoot), noCgroupFS)
		if !okLeaf || gotLeaf != 8589934592 || !unresolvedLeaf {
			t.Fatalf("parseCgroupMemoryLimit(empty mountinfo + 0::/child/leaf with leaf at /sys/fs/cgroup) = (%d, %v, %v), want (8589934592, true, true)", gotLeaf, okLeaf, unresolvedLeaf)
		}
	})

	t.Run("private namespace with only out-of-namespace /../.. mount reports UnresolvedConstraint without fabricating byte limit", func(t *testing.T) {
		mountinfo := "36 29 0:26 /../.. /sys/fs/cgroup ro,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
		files := map[string]string{
			"/sys/fs/cgroup/memory.max":  "max\n",
			"/sys/fs/cgroup/memory.high": "max\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "0::/\n", reader(files), noCgroupFS)
		if ok || got != 0 || !unresolved {
			t.Fatalf("parseCgroupMemoryLimit(/../.. host bind mount) = (%d, %v, %v), want (0, false, true)", got, ok, unresolved)
		}
	})

	t.Run("ancestor /.. mount limit takes precedence over looser in-namespace limit while /../peer stays excluded", func(t *testing.T) {
		mountinfo := "36 29 0:26 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n" +
			"37 29 0:26 /.. /mnt/parent-cgroup ro,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n" +
			"38 29 0:26 /../peer /mnt/peer-cgroup ro,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
		files := map[string]string{
			"/sys/fs/cgroup/memory.max":      "8589934592\n",
			"/sys/fs/cgroup/memory.high":     "max\n",
			"/mnt/parent-cgroup/memory.max":  "2147483648\n",
			"/mnt/parent-cgroup/memory.high": "max\n",
			"/mnt/peer-cgroup/memory.max":    "1073741824\n",
			"/mnt/peer-cgroup/memory.high":   "1073741824\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "0::/\n", reader(files), noCgroupFS)
		if !ok || got != 2147483648 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(parent /.. + own / + /../peer) = (%d, %v, %v), want (2147483648, true, false)", got, ok, unresolved)
		}
	})

	t.Run("hybrid visible v2 mount without memory controller does not mask hidden v1 memory hierarchy", func(t *testing.T) {
		mountinfo := "36 29 0:26 / /sys/fs/cgroup/unified rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
		files := map[string]string{}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "0::/\n5:memory:/\n", reader(files), noCgroupFS)
		if ok || got != 0 || !unresolved {
			t.Fatalf("parseCgroupMemoryLimit(hybrid hidden v1 memory) = (%d, %v, %v), want (0, false, true)", got, ok, unresolved)
		}
	})

	t.Run("private namespace ignores sibling mounts and reads own hierarchy", func(t *testing.T) {
		mountinfo := "36 29 0:26 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n" +
			"37 29 0:26 /sibling /mnt/sibling-in-ns ro,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n" +
			"38 29 0:26 /../sibling /mnt/sibling-parent ro,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
		files := map[string]string{
			"/sys/fs/cgroup/memory.max":       "8589934592\n",
			"/sys/fs/cgroup/memory.high":      "max\n",
			"/mnt/sibling-in-ns/memory.max":   "2147483648\n",
			"/mnt/sibling-parent/memory.max":  "2147483648\n",
			"/mnt/sibling-in-ns/memory.high":  "2147483648\n",
			"/mnt/sibling-parent/memory.high": "2147483648\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "0::/\n", reader(files), noCgroupFS)
		if !ok || got != 8589934592 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(own + sibling mounts) = (%d, %v, %v), want (8589934592, true, false)", got, ok, unresolved)
		}
	})

	t.Run("zero memory.high throttle is preserved over 64 GiB physical RAM", func(t *testing.T) {
		files := map[string]string{
			"/sys/fs/cgroup/memory.max":  "max\n",
			"/sys/fs/cgroup/memory.high": "0\n",
		}
		got := resolveEffectiveMemoryLimit(
			func() (uint64, bool) { return 64 << 30, true },
			func() (uint64, bool, bool) {
				return parseCgroupMemoryLimit(stdV2Mountinfo, "0::/\n", reader(files), noCgroupFS)
			},
			func() (uint64, bool) { return 0, false },
		)
		if !got.Known || got.Bytes != 0 || got.UnresolvedConstraint {
			t.Fatalf("resolveEffectiveMemoryLimit(memory.high=0, 64 GiB RAM) = %+v, want {Bytes:0 Known:true}", got)
		}
	})

	t.Run("permission error on own cgroup preserves UnresolvedConstraint alongside readable parent limit", func(t *testing.T) {
		mountinfo := "36 29 0:26 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
		deniedReader := func(p string) ([]byte, error) {
			switch p {
			case "/sys/fs/cgroup/app/memory.max", "/sys/fs/cgroup/app/memory.high":
				return nil, fs.ErrPermission
			case "/sys/fs/cgroup/memory.max":
				return []byte("8589934592\n"), nil
			case "/sys/fs/cgroup/memory.high":
				return []byte("max\n"), nil
			default:
				return nil, fs.ErrNotExist
			}
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "0::/app\n", deniedReader, noCgroupFS)
		if !ok || got != 8589934592 || !unresolved {
			t.Fatalf("parseCgroupMemoryLimit(EACCES leaf + 8 GiB parent) = (%d, %v, %v), want (8589934592, true, true)", got, ok, unresolved)
		}
	})

	t.Run("duplicate mount with permission error does not override readable standard mount", func(t *testing.T) {
		mountinfo := "35 29 0:26 / /mnt/restricted-cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n" +
			"36 29 0:26 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
		aliasReader := func(p string) ([]byte, error) {
			switch p {
			case "/mnt/restricted-cgroup/memory.max", "/mnt/restricted-cgroup/memory.high":
				return nil, fs.ErrPermission
			case "/sys/fs/cgroup/memory.max":
				return []byte("8589934592\n"), nil
			case "/sys/fs/cgroup/memory.high":
				return []byte("max\n"), nil
			default:
				return nil, fs.ErrNotExist
			}
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "0::/\n", aliasReader, noCgroupFS)
		if !ok || got != 8589934592 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(denied alias + readable mount) = (%d, %v, %v), want (8589934592, true, false)", got, ok, unresolved)
		}
	})

	t.Run("cgroup v1 leaf memory.stat hierarchical_memory_limit enforces tighter parent limit and resolves denied local limit file", func(t *testing.T) {
		mountinfo := "31 24 0:28 / /sys/fs/cgroup/memory rw,noatime - cgroup cgroup rw,memory\n"
		files := map[string]string{
			"/sys/fs/cgroup/memory/memory.limit_in_bytes": "8589934592\n",
			"/sys/fs/cgroup/memory/memory.stat":           "cache 1024\nhierarchical_memory_limit 2147483648\nrss 4096\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "5:memory:/\n", reader(files), noCgroupFS)
		if !ok || got != 2147483648 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(v1 hierarchical_memory_limit) = (%d, %v, %v), want (2147483648, true, false)", got, ok, unresolved)
		}

		deniedLocalReader := func(p string) ([]byte, error) {
			switch p {
			case "/sys/fs/cgroup/memory/memory.limit_in_bytes":
				return nil, fs.ErrPermission
			case "/sys/fs/cgroup/memory/memory.stat":
				return []byte("hierarchical_memory_limit 8589934592\n"), nil
			default:
				return nil, fs.ErrNotExist
			}
		}
		got2, ok2, unresolved2 := parseCgroupMemoryLimit(mountinfo, "5:memory:/\n", deniedLocalReader, noCgroupFS)
		if !ok2 || got2 != 8589934592 || unresolved2 {
			t.Fatalf("parseCgroupMemoryLimit(v1 denied local + readable stat) = (%d, %v, %v), want (8589934592, true, false)", got2, ok2, unresolved2)
		}
	})

	t.Run("empty tmpfs covering own cgroup leaf leaves constraint unresolved while unmasked subtree_control-disabled leaf resolves", func(t *testing.T) {
		files := map[string]string{
			"/sys/fs/cgroup/memory.max":  "8589934592\n",
			"/sys/fs/cgroup/memory.high": "max\n",
		}
		// 1. Covering tmpfs in mountinfo masks /sys/fs/cgroup/leaf.
		maskedMountinfo := "36 29 0:26 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n" +
			"42 36 0:39 / /sys/fs/cgroup/leaf ro,nosuid,nodev,noexec,relatime - tmpfs tmpfs ro\n"
		got, ok, unresolved := parseCgroupMemoryLimit(maskedMountinfo, "0::/leaf\n", reader(files), func(string) bool { return false })
		if !ok || got != 8589934592 || !unresolved {
			t.Fatalf("parseCgroupMemoryLimit(mountinfo tmpfs over /leaf) = (%d, %v, %v), want (8589934592, true, true)", got, ok, unresolved)
		}

		// 2. Even without mountinfo tmpfs entry, statfs rejecting non-cgroup2 leaf marks unresolved.
		plainMountinfo := "36 29 0:26 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
		got2, ok2, unresolved2 := parseCgroupMemoryLimit(plainMountinfo, "0::/leaf\n", reader(files), func(string) bool { return false })
		if !ok2 || got2 != 8589934592 || !unresolved2 {
			t.Fatalf("parseCgroupMemoryLimit(non-cgroupfs /leaf) = (%d, %v, %v), want (8589934592, true, true)", got2, ok2, unresolved2)
		}

		// 3. Genuine cgroup2 leaf without +memory enabled in subtree_control (statfs == CGROUP2_SUPER_MAGIC) resolves cleanly with a single statfs call.
		statfsCalls := 0
		got3, ok3, unresolved3 := parseCgroupMemoryLimit(plainMountinfo, "0::/leaf\n", reader(files), func(dir string) bool {
			statfsCalls++
			return dir == "/sys/fs/cgroup/leaf"
		})
		if !ok3 || got3 != 8589934592 || unresolved3 || statfsCalls != 1 {
			t.Fatalf("parseCgroupMemoryLimit(genuine cgroup2 /leaf without +memory) = (%d, %v, %v, statfsCalls=%d), want (8589934592, true, false, 1)", got3, ok3, unresolved3, statfsCalls)
		}
	})

	t.Run("v1 denied memory.stat with parent outside visible mount stays unresolved", func(t *testing.T) {
		mountinfo := "31 24 0:28 /leaf /sys/fs/cgroup/memory rw,noatime - cgroup cgroup rw,memory\n"
		deniedStatReader := func(p string) ([]byte, error) {
			switch p {
			case "/sys/fs/cgroup/memory/memory.limit_in_bytes":
				return []byte("8589934592\n"), nil
			case "/sys/fs/cgroup/memory/memory.stat":
				return nil, fs.ErrPermission
			default:
				return nil, fs.ErrNotExist
			}
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "5:memory:/leaf\n", deniedStatReader, noCgroupFS)
		if !ok || got != 8589934592 || !unresolved {
			t.Fatalf("parseCgroupMemoryLimit(v1 denied stat + hidden parent) = (%d, %v, %v), want (8589934592, true, true)", got, ok, unresolved)
		}
	})

	t.Run("mount --move cgroup listed before parent tmpfs in mountinfo resolves via parentID tree", func(t *testing.T) {
		// Mount 97 (cgroup2, parentID=98) sits on top of mount 98 (tmpfs, parentID=22),
		// even though mountinfo lists line 97 before line 98.
		mountinfo := "97 98 0:26 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n" +
			"98 22 0:39 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw\n"
		files := map[string]string{
			"/sys/fs/cgroup/memory.max":  "8589934592\n",
			"/sys/fs/cgroup/memory.high": "max\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "0::/\n", reader(files), noCgroupFS)
		if !ok || got != 8589934592 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(mount --move cgroup over tmpfs) = (%d, %v, %v), want (8589934592, true, false)", got, ok, unresolved)
		}
	})

	t.Run("tmpfs covering parent while child bind mount remains readable stays unresolved", func(t *testing.T) {
		mountinfo := "36 22 0:26 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n" +
			"42 36 0:39 / /sys/fs/cgroup ro,nosuid,nodev,noexec,relatime - tmpfs tmpfs ro\n" +
			"43 42 0:26 /child /sys/fs/cgroup/child rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
		files := map[string]string{
			"/sys/fs/cgroup/child/memory.max":  "8589934592\n",
			"/sys/fs/cgroup/child/memory.high": "max\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "0::/child\n", reader(files), noCgroupFS)
		if !ok || got != 8589934592 || !unresolved {
			t.Fatalf("parseCgroupMemoryLimit(tmpfs over parent + readable child bind mount) = (%d, %v, %v), want (8589934592, true, true)", got, ok, unresolved)
		}
	})

	t.Run("/dev/null bind mount covering child memory.max stays unresolved", func(t *testing.T) {
		mountinfo := "36 22 0:26 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n" +
			"50 36 0:5 /null /sys/fs/cgroup/child/memory.max rw,nosuid - devtmpfs devtmpfs rw\n"
		files := map[string]string{
			"/sys/fs/cgroup/memory.max":        "8589934592\n",
			"/sys/fs/cgroup/memory.high":       "max\n",
			"/sys/fs/cgroup/child/memory.max":  "",
			"/sys/fs/cgroup/child/memory.high": "max\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "0::/child\n", reader(files), noCgroupFS)
		if !ok || got != 8589934592 || !unresolved {
			t.Fatalf("parseCgroupMemoryLimit(/dev/null over child memory.max) = (%d, %v, %v), want (8589934592, true, true)", got, ok, unresolved)
		}
	})

	t.Run("split readability across two mounts combines memory.max and memory.high cleanly", func(t *testing.T) {
		mountinfo := "36 22 0:26 / /mnt/cgroup-a rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n" +
			"37 22 0:26 / /mnt/cgroup-b rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
		splitReader := func(p string) ([]byte, error) {
			switch p {
			case "/mnt/cgroup-a/memory.max":
				return []byte("8589934592\n"), nil
			case "/mnt/cgroup-a/memory.high":
				return nil, fs.ErrPermission
			case "/mnt/cgroup-b/memory.max":
				return nil, fs.ErrPermission
			case "/mnt/cgroup-b/memory.high":
				return []byte("max\n"), nil
			default:
				return nil, fs.ErrNotExist
			}
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "0::/\n", splitReader, noCgroupFS)
		if !ok || got != 8589934592 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(split memory.max + memory.high across mounts) = (%d, %v, %v), want (8589934592, true, false)", got, ok, unresolved)
		}
	})

	t.Run("shadowed bind mount under tmpfs-covered parent directory never attributes peer cgroup limit", func(t *testing.T) {
		// 1. Process's 2 GiB cgroup at /layer/budget (id=30) is shadowed by tmpfs at /layer (id=40),
		// with an 8 GiB peer mounted at /layer/budget (id=50) inside the new tmpfs.
		mountinfoHidden := "20 1 0:20 / / rw - overlay overlay rw\n" +
			"30 20 0:26 / /layer/budget rw - cgroup2 cgroup2 rw\n" +
			"40 20 0:39 / /layer rw - tmpfs tmpfs rw\n" +
			"50 40 0:26 /peer /layer/budget rw - cgroup2 cgroup2 rw\n"
		peer8Files := map[string]string{
			"/layer/budget/memory.max":  "8589934592\n",
			"/layer/budget/memory.high": "max\n",
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfoHidden, "0::/\n", reader(peer8Files), noCgroupFS)
		if ok || got != 0 || !unresolved {
			t.Fatalf("parseCgroupMemoryLimit(hidden 2 GiB + 8 GiB peer) = (%d, %v, %v), want (0, false, true)", got, ok, unresolved)
		}

		// 2. Process's own 8 GiB limit remains visible at /sys/fs/cgroup (id=25), while a 2 GiB peer
		// sits at the shadowed /layer/budget pathname (id=50).
		mountinfoVisible := "20 1 0:20 / / rw - overlay overlay rw\n" +
			"25 20 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n" +
			"30 20 0:26 / /layer/budget rw - cgroup2 cgroup2 rw\n" +
			"40 20 0:39 / /layer rw - tmpfs tmpfs rw\n" +
			"50 40 0:26 /peer /layer/budget rw - cgroup2 cgroup2 rw\n"
		peer2Files := map[string]string{
			"/sys/fs/cgroup/memory.max":  "8589934592\n",
			"/sys/fs/cgroup/memory.high": "max\n",
			"/layer/budget/memory.max":   "2147483648\n",
			"/layer/budget/memory.high":  "2147483648\n",
		}
		got2, ok2, unresolved2 := parseCgroupMemoryLimit(mountinfoVisible, "0::/\n", reader(peer2Files), noCgroupFS)
		if !ok2 || got2 != 8589934592 || unresolved2 {
			t.Fatalf("parseCgroupMemoryLimit(visible 8 GiB + 2 GiB peer at shadowed path) = (%d, %v, %v), want (8589934592, true, false)", got2, ok2, unresolved2)
		}
	})

	t.Run("verified absence of v2 child memory controls settles across inaccessible alias mount", func(t *testing.T) {
		for _, deniedFirst := range []bool{false, true} {
			var mountinfo string
			if deniedFirst {
				mountinfo = "37 22 0:26 /leaf /mnt/denied-leaf rw - cgroup2 cgroup2 rw\n" +
					"36 22 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n"
			} else {
				mountinfo = "36 22 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n" +
					"37 22 0:26 /leaf /mnt/denied-leaf rw - cgroup2 cgroup2 rw\n"
			}
			aliasReader := func(p string) ([]byte, error) {
				switch p {
				case "/sys/fs/cgroup/memory.max":
					return []byte("8589934592\n"), nil
				case "/sys/fs/cgroup/memory.high":
					return []byte("max\n"), nil
				case "/mnt/denied-leaf/memory.max", "/mnt/denied-leaf/memory.high":
					return nil, fs.ErrPermission
				default:
					return nil, fs.ErrNotExist
				}
			}
			got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "0::/leaf\n", aliasReader, func(dir string) bool {
				return dir == "/sys/fs/cgroup/leaf"
			})
			if !ok || got != 8589934592 || unresolved {
				t.Fatalf("parseCgroupMemoryLimit(verified absence + denied alias, deniedFirst=%v) = (%d, %v, %v), want (8589934592, true, false)", deniedFirst, got, ok, unresolved)
			}
		}
	})

	t.Run("v1 combines readable local leaf limit with immediate parent /.. hierarchical_memory_limit when leaf memory.stat is denied", func(t *testing.T) {
		mountinfo := "31 24 0:28 / /sys/fs/cgroup/memory rw,noatime - cgroup cgroup rw,memory\n" +
			"32 24 0:28 /.. /mnt/parent-memory ro,noatime - cgroup cgroup rw,memory\n"
		customReader := func(p string) ([]byte, error) {
			switch p {
			case "/sys/fs/cgroup/memory/memory.limit_in_bytes":
				return []byte("8589934592\n"), nil
			case "/sys/fs/cgroup/memory/memory.stat":
				return nil, fs.ErrPermission
			case "/mnt/parent-memory/memory.stat":
				return []byte("hierarchical_memory_limit 8589934592\n"), nil
			default:
				return nil, fs.ErrNotExist
			}
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "5:memory:/\n", customReader, noCgroupFS)
		if !ok || got != 8589934592 || unresolved {
			t.Fatalf("parseCgroupMemoryLimit(v1 leaf local + /.. parent stat) = (%d, %v, %v), want (8589934592, true, false)", got, ok, unresolved)
		}

		// A gap at /.. (only /../.. mounted) must remain unresolved.
		gapMountinfo := "31 24 0:28 / /sys/fs/cgroup/memory rw,noatime - cgroup cgroup rw,memory\n" +
			"32 24 0:28 /../.. /mnt/parent-memory ro,noatime - cgroup cgroup rw,memory\n"
		gotGap, okGap, unresolvedGap := parseCgroupMemoryLimit(gapMountinfo, "5:memory:/\n", customReader, noCgroupFS)
		if !okGap || gotGap != 8589934592 || !unresolvedGap {
			t.Fatalf("parseCgroupMemoryLimit(v1 leaf local + /../.. gap) = (%d, %v, %v), want (8589934592, true, true)", gotGap, okGap, unresolvedGap)
		}
	})

	t.Run("leaf-only cgroup v2 bind mount marks hidden parent unresolved instead of trusting looser leaf limit", func(t *testing.T) {
		fullMountinfo := "36 22 0:26 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
		fullFiles := map[string]string{
			"/sys/fs/cgroup/memory.max":             "max\n",
			"/sys/fs/cgroup/memory.high":            "max\n",
			"/sys/fs/cgroup/child/memory.max":       "2147483648\n",
			"/sys/fs/cgroup/child/memory.high":      "max\n",
			"/sys/fs/cgroup/child/leaf/memory.max":  "8589934592\n",
			"/sys/fs/cgroup/child/leaf/memory.high": "max\n",
		}
		gotFull, okFull, unresolvedFull := parseCgroupMemoryLimit(fullMountinfo, "0::/child/leaf\n", reader(fullFiles), noCgroupFS)
		if !okFull || gotFull != 2147483648 || unresolvedFull {
			t.Fatalf("parseCgroupMemoryLimit(full /child/leaf hierarchy) = (%d, %v, %v), want (2147483648, true, false)", gotFull, okFull, unresolvedFull)
		}

		leafOnlyMountinfo := "36 22 0:26 /child/leaf /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
		leafOnlyFiles := map[string]string{
			"/sys/fs/cgroup/memory.max":  "8589934592\n",
			"/sys/fs/cgroup/memory.high": "max\n",
		}
		gotLeaf, okLeaf, unresolvedLeaf := parseCgroupMemoryLimit(leafOnlyMountinfo, "0::/child/leaf\n", reader(leafOnlyFiles), noCgroupFS)
		if !okLeaf || gotLeaf != 8589934592 || !unresolvedLeaf {
			t.Fatalf("parseCgroupMemoryLimit(leaf-only /child/leaf bind mount) = (%d, %v, %v), want (8589934592, true, true)", gotLeaf, okLeaf, unresolvedLeaf)
		}
	})

	t.Run("cgroup v1 reads only leaf memory.stat on 5-level readable hierarchy and stops at first ancestor stat fallback", func(t *testing.T) {
		mountinfo := "31 24 0:28 / /sys/fs/cgroup/memory rw,noatime - cgroup cgroup rw,memory\n"
		fiveLevelFiles := map[string]string{
			"/sys/fs/cgroup/memory/memory.limit_in_bytes":         "9223372036854771712\n",
			"/sys/fs/cgroup/memory/memory.stat":                   "hierarchical_memory_limit 9223372036854771712\n",
			"/sys/fs/cgroup/memory/a/memory.limit_in_bytes":       "9223372036854771712\n",
			"/sys/fs/cgroup/memory/a/memory.stat":                 "hierarchical_memory_limit 9223372036854771712\n",
			"/sys/fs/cgroup/memory/a/b/memory.limit_in_bytes":     "8589934592\n",
			"/sys/fs/cgroup/memory/a/b/memory.stat":               "hierarchical_memory_limit 8589934592\n",
			"/sys/fs/cgroup/memory/a/b/c/memory.limit_in_bytes":   "9223372036854771712\n",
			"/sys/fs/cgroup/memory/a/b/c/memory.stat":             "hierarchical_memory_limit 8589934592\n",
			"/sys/fs/cgroup/memory/a/b/c/d/memory.limit_in_bytes": "9223372036854771712\n",
			"/sys/fs/cgroup/memory/a/b/c/d/memory.stat":           "hierarchical_memory_limit 8589934592\n",
		}
		totalReads := 0
		statReads := 0
		countingReader := func(p string) ([]byte, error) {
			totalReads++
			if len(p) >= len("/memory.stat") && p[len(p)-len("/memory.stat"):] == "/memory.stat" {
				statReads++
			}
			if content, ok := fiveLevelFiles[p]; ok {
				return []byte(content), nil
			}
			return nil, fs.ErrNotExist
		}
		got, ok, unresolved := parseCgroupMemoryLimit(mountinfo, "5:memory:/a/b/c/d\n", countingReader, noCgroupFS)
		if !ok || got != 8589934592 || unresolved || statReads != 1 || totalReads != 1 {
			t.Fatalf("parseCgroupMemoryLimit(5-level v1 readable) = (%d, %v, %v, statReads=%d, totalReads=%d), want (8589934592, true, false, 1, 1)",
				got, ok, unresolved, statReads, totalReads)
		}

		// When leaf memory.stat is denied, walk up one step (leaf limit_in_bytes + parent /a/b/c/memory.stat) and stop.
		fallbackReads := 0
		fallbackReader := func(p string) ([]byte, error) {
			fallbackReads++
			if p == "/sys/fs/cgroup/memory/a/b/c/d/memory.stat" {
				return nil, fs.ErrPermission
			}
			if content, ok := fiveLevelFiles[p]; ok {
				return []byte(content), nil
			}
			return nil, fs.ErrNotExist
		}
		got2, ok2, unresolved2 := parseCgroupMemoryLimit(mountinfo, "5:memory:/a/b/c/d\n", fallbackReader, noCgroupFS)
		if !ok2 || got2 != 8589934592 || unresolved2 || fallbackReads != 3 {
			t.Fatalf("parseCgroupMemoryLimit(5-level v1 parent stat fallback) = (%d, %v, %v, reads=%d), want (8589934592, true, false, 3)",
				got2, ok2, unresolved2, fallbackReads)
		}
	})

	t.Run("probeLinuxCgroupMemoryLimit supports valid procfs aliases while rejecting peer and zero-byte spoofing", func(t *testing.T) {
		directProcEval := func(p string) (string, error) {
			if p == "/proc" {
				return "/proc", nil
			}
			return "", fs.ErrNotExist
		}
		proc35Link := func(p string) (string, error) {
			if p == "/proc/self" {
				return "35", nil
			}
			return "", fs.ErrNotExist
		}
		isProc := func(p string) bool {
			return strings.HasPrefix(p, "/proc/") || strings.HasPrefix(p, "/run/proc/")
		}

		// 1. Non-cgroup kernel: /proc/35/mountinfo readable without cgroup mounts, /proc/35/cgroup ENOENT -> resolved unbounded.
		nonCgroupFiles := map[string]string{
			"/proc/35/mountinfo": "20 1 0:20 / / rw - ext4 /dev/sda1 rw\n21 20 0:21 / /proc rw - proc proc rw\n",
		}
		if got, ok, unresolved := probeLinuxCgroupMemoryLimit(reader(nonCgroupFiles), directProcEval, proc35Link, isProc, noCgroupFS); ok || got != 0 || unresolved {
			t.Fatalf("probeLinuxCgroupMemoryLimit(CONFIG_CGROUPS=n) = (%d, %v, %v), want (0, false, false)", got, ok, unresolved)
		}

		// 2. Unmounted /proc (/proc/self readlink fails) -> unresolved=true.
		noProcLink := func(string) (string, error) { return "", fs.ErrNotExist }
		if got, ok, unresolved := probeLinuxCgroupMemoryLimit(reader(nil), directProcEval, noProcLink, isProc, noCgroupFS); ok || got != 0 || !unresolved {
			t.Fatalf("probeLinuxCgroupMemoryLimit(unmounted /proc) = (%d, %v, %v), want (0, false, true)", got, ok, unresolved)
		}

		// 3. Valid procfs aliases keep unresolved=false (full Program cap):
		//    3a. Chroot where /proc symlinks to a genuine procfs mount at /run/proc.
		runProcEval := func(p string) (string, error) {
			if p == "/proc" {
				return "/run/proc", nil
			}
			return "", fs.ErrNotExist
		}
		runProc35Link := func(p string) (string, error) {
			if p == "/run/proc/self" {
				return "35", nil
			}
			return "", fs.ErrNotExist
		}
		chrootSymlinkFiles := map[string]string{
			"/run/proc/35/mountinfo": "20 1 0:20 / / rw - overlay overlay rw\n" +
				"21 20 0:21 / /run/proc rw - proc proc rw\n" +
				"36 20 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n",
			"/run/proc/35/cgroup":        "0::/\n",
			"/sys/fs/cgroup/memory.max":  "8589934592\n",
			"/sys/fs/cgroup/memory.high": "max\n",
		}
		if got, ok, unresolved := probeLinuxCgroupMemoryLimit(reader(chrootSymlinkFiles), runProcEval, runProc35Link, isProc, noCgroupFS); !ok || got != 8589934592 || unresolved {
			t.Fatalf("probeLinuxCgroupMemoryLimit(/proc -> /run/proc symlink) = (%d, %v, %v), want (8589934592, true, false)", got, ok, unresolved)
		}

		//    3b. Reader's own /proc/35/cgroup bind-mounted read-only over itself (same procfs dev + /35/cgroup root).
		selfROBindFiles := map[string]string{
			"/proc/35/mountinfo": "20 1 0:20 / / rw - overlay overlay rw\n" +
				"21 20 0:21 / /proc rw - proc proc rw\n" +
				"36 20 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n" +
				"55 21 0:21 /35/cgroup /proc/35/cgroup ro - proc proc rw\n",
			"/proc/35/cgroup":            "0::/\n",
			"/sys/fs/cgroup/memory.max":  "8589934592\n",
			"/sys/fs/cgroup/memory.high": "max\n",
		}
		if got, ok, unresolved := probeLinuxCgroupMemoryLimit(reader(selfROBindFiles), directProcEval, proc35Link, isProc, noCgroupFS); !ok || got != 8589934592 || unresolved {
			t.Fatalf("probeLinuxCgroupMemoryLimit(self RO bind at /proc/35/cgroup) = (%d, %v, %v), want (8589934592, true, false)", got, ok, unresolved)
		}

		// 4. Peer process's real procfs cgroup file (/99/cgroup -> 0::/peer with 8 GiB limit) or foreign
		// procfs superblock (0:99) bind-mounted at /proc/35/cgroup while reader's own /own enforces 2 GiB.
		baseHierarchyFiles := map[string]string{
			"/sys/fs/cgroup/memory.max":       "max\n",
			"/sys/fs/cgroup/memory.high":      "max\n",
			"/sys/fs/cgroup/own/memory.max":   "2147483648\n",
			"/sys/fs/cgroup/own/memory.high":  "max\n",
			"/sys/fs/cgroup/peer/memory.max":  "8589934592\n",
			"/sys/fs/cgroup/peer/memory.high": "max\n",
		}
		peerBoundOverNumericCgroup := map[string]string{
			"/proc/35/mountinfo": "20 1 0:20 / / rw - overlay overlay rw\n" +
				"21 20 0:21 / /proc rw - proc proc rw\n" +
				"36 20 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n" +
				"55 21 0:21 /99/cgroup /proc/35/cgroup ro - proc proc rw\n",
			"/proc/35/cgroup": "0::/peer\n",
		}
		for k, v := range baseHierarchyFiles {
			peerBoundOverNumericCgroup[k] = v
		}
		if got, ok, unresolved := probeLinuxCgroupMemoryLimit(reader(peerBoundOverNumericCgroup), directProcEval, proc35Link, isProc, noCgroupFS); !ok || got != 8589934592 || !unresolved {
			t.Fatalf("probeLinuxCgroupMemoryLimit(peer procfs bound at /proc/35/cgroup) = (%d, %v, %v), want (8589934592, true, true)", got, ok, unresolved)
		}

		foreignProcNSBound := map[string]string{
			"/proc/35/mountinfo": "20 1 0:20 / / rw - overlay overlay rw\n" +
				"21 20 0:21 / /proc rw - proc proc rw\n" +
				"36 20 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n" +
				"55 21 0:99 /35/cgroup /proc/35/cgroup ro - proc proc rw\n",
			"/proc/35/cgroup": "0::/peer\n",
		}
		for k, v := range baseHierarchyFiles {
			foreignProcNSBound[k] = v
		}
		if got, ok, unresolved := probeLinuxCgroupMemoryLimit(reader(foreignProcNSBound), directProcEval, proc35Link, isProc, noCgroupFS); !ok || got != 8589934592 || !unresolved {
			t.Fatalf("probeLinuxCgroupMemoryLimit(foreign procfs dev bound at /proc/35/cgroup) = (%d, %v, %v), want (8589934592, true, true)", got, ok, unresolved)
		}

		// 5. /dev/null bound over /proc/35/mountinfo (0-byte read) while process belongs to /child/leaf
		// and only the leaf cgroup is mounted at /mnt/leaf (standard /sys/fs/cgroup has no controls).
		emptyMountinfoLeafOnly := map[string]string{
			"/proc/35/mountinfo":   "",
			"/proc/35/cgroup":      "0::/child/leaf\n",
			"/mnt/leaf/memory.max": "8589934592\n",
		}
		gotZero, okZero, unresolvedZero := probeLinuxCgroupMemoryLimit(reader(emptyMountinfoLeafOnly), directProcEval, proc35Link, isProc, noCgroupFS)
		if okZero || gotZero != 0 || !unresolvedZero {
			t.Fatalf("probeLinuxCgroupMemoryLimit(zero-byte mountinfo + leaf-only mount) = (%d, %v, %v), want (0, false, true)", gotZero, okZero, unresolvedZero)
		}
		eff := resolveEffectiveMemoryLimit(
			func() (uint64, bool) { return 64 << 30, true },
			func() (uint64, bool, bool) { return gotZero, okZero, unresolvedZero },
			func() (uint64, bool) { return 0, false },
		)
		if !eff.Known || eff.Bytes != 64<<30 || !eff.UnresolvedConstraint {
			t.Fatalf("resolveEffectiveMemoryLimit(zero-byte mountinfo + 64 GiB host) = %+v, want UnresolvedConstraint=true", eff)
		}
	})
}
