package main

import (
	"math"
	"os"
	"runtime/debug"
	"testing"

	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

func unsetGoMemLimitEnvForTest(t *testing.T) {
	t.Helper()
	// Register restoration of the original environment state with testing.T
	// before unsetting GOMEMLIMIT so both set and unset states are restored.
	t.Setenv("GOMEMLIMIT", "")
	if err := os.Unsetenv("GOMEMLIMIT"); err != nil {
		t.Fatalf("os.Unsetenv(GOMEMLIMIT): %v", err)
	}
}

func TestConfigureContainerMemoryLimit(t *testing.T) {
	if containerGoMemLimitFraction != 0.75 ||
		containerGoMemLimitMinReserve != 256<<20 ||
		containerGoMemLimitMaxReserve != 1<<30 ||
		containerGoMemLimitFloor != 256<<20 {
		t.Fatalf("unexpected container GOMEMLIMIT defaults: fraction=%v minReserve=%d maxReserve=%d floor=%d",
			containerGoMemLimitFraction,
			containerGoMemLimitMinReserve,
			containerGoMemLimitMaxReserve,
			containerGoMemLimitFloor,
		)
	}

	t.Run("explicit GOMEMLIMIT env var is respected (no-op)", func(t *testing.T) {
		for _, envVal := range []string{"512MiB", "off"} {
			t.Run(envVal, func(t *testing.T) {
				prev := debug.SetMemoryLimit(math.MaxInt64)
				t.Cleanup(func() { debug.SetMemoryLimit(prev) })
				t.Setenv("GOMEMLIMIT", envVal)

				applied, ok := configureContainerMemoryLimit()
				if ok || applied != 0 {
					t.Fatalf("configureContainerMemoryLimit() with GOMEMLIMIT=%q = (%d, %v), want (0, false)",
						envVal, applied, ok)
				}
				if cur := debug.SetMemoryLimit(-1); cur != math.MaxInt64 {
					t.Fatalf("runtime memory limit = %d, want MaxInt64", cur)
				}
			})
		}
	})

	t.Run("already-set debug.SetMemoryLimit is respected (no-op)", func(t *testing.T) {
		prev := debug.SetMemoryLimit(1 << 30)
		t.Cleanup(func() { debug.SetMemoryLimit(prev) })
		unsetGoMemLimitEnvForTest(t)

		applied, ok := configureContainerMemoryLimit()
		if ok || applied != 0 {
			t.Fatalf("configureContainerMemoryLimit() with active runtime limit = (%d, %v), want (0, false)",
				applied, ok)
		}
		if cur := debug.SetMemoryLimit(-1); cur != 1<<30 {
			t.Fatalf("runtime memory limit = %d, want 1 GiB", cur)
		}
	})

	t.Run("applies only under container quota and preserves EffectiveMemoryLimit", func(t *testing.T) {
		prev := debug.SetMemoryLimit(math.MaxInt64)
		unsetGoMemLimitEnvForTest(t)

		beforeEff := sysmem.EffectiveMemoryLimit()
		applied, ok := configureContainerMemoryLimit()
		t.Cleanup(func() {
			if ok {
				// Clear any auto-applied marker in sysmem before restoring prev.
				debug.SetMemoryLimit(math.MaxInt64)
				_ = sysmem.EffectiveMemoryLimit()
			}
			debug.SetMemoryLimit(prev)
		})

		afterEff := sysmem.EffectiveMemoryLimit()
		if afterEff != beforeEff {
			t.Fatalf("EffectiveMemoryLimit() changed after configureContainerMemoryLimit(): before=%+v after=%+v (applied=%d, ok=%v)",
				beforeEff, afterEff, applied, ok)
		}

		quota, hasQuota, _ := sysmem.ContainerMemoryLimit()
		if !hasQuota || quota <= containerGoMemLimitFloor || quota >= math.MaxInt64 {
			if ok || applied != 0 {
				t.Fatalf("configureContainerMemoryLimit() without eligible container quota (%d, %v) = (%d, %v), want (0, false)",
					quota, hasQuota, applied, ok)
			}
			if cur := debug.SetMemoryLimit(-1); cur != math.MaxInt64 {
				t.Fatalf("runtime memory limit without container quota = %d, want MaxInt64", cur)
			}
			return
		}

		if !ok || uint64(applied) < containerGoMemLimitFloor || uint64(applied) >= quota {
			t.Fatalf("configureContainerMemoryLimit() under quota %d = (%d, %v), want in [%d, %d)",
				quota, applied, ok, uint64(containerGoMemLimitFloor), quota)
		}
		if cur := debug.SetMemoryLimit(-1); cur != applied {
			t.Fatalf("runtime memory limit = %d, want %d", cur, applied)
		}
		if applied2, ok2 := configureContainerMemoryLimit(); ok2 || applied2 != 0 {
			t.Fatalf("second configureContainerMemoryLimit() = (%d, %v), want (0, false)", applied2, ok2)
		}
	})
}
