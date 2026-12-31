//go:build darwin

// cspell:ignore memsize

package sysmem

import "golang.org/x/sys/unix"

func hostPhysicalMemoryBytes() (uint64, bool) {
	total, err := unix.SysctlUint64("hw.memsize")
	if err != nil || total == 0 {
		return 0, false
	}
	return total, true
}

func platformDynamicMemoryLimit() (uint64, bool, bool) {
	return 0, false, false
}

func platformContainerMemoryLimit() (uint64, bool, bool) {
	return 0, false, false
}
