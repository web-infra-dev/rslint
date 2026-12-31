package main

import "github.com/web-infra-dev/rslint/internal/utils/sysmem"

const (
	// Container GOMEMLIMIT defaults: keep Go's heap soft ceiling below the
	// active container/job quota so OS page cache, non-heap memory, and sibling
	// processes (such as the Node CLI parent and JS plugin workers) sharing the
	// same container quota retain headroom without starving Go's GC.
	containerGoMemLimitFraction   = 0.75
	containerGoMemLimitMinReserve = 256 << 20 // 256 MiB
	containerGoMemLimitMaxReserve = 1 << 30   // 1 GiB
	containerGoMemLimitFloor      = 256 << 20 // 256 MiB
)

func configureContainerMemoryLimit() (int64, bool) {
	return sysmem.ApplyContainerGoMemoryLimit(
		containerGoMemLimitFraction,
		containerGoMemLimitMinReserve,
		containerGoMemLimitMaxReserve,
		containerGoMemLimitFloor,
	)
}
