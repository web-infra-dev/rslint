//go:build !darwin && !linux && !windows

package utils

func hostPhysicalMemoryBytes() (uint64, bool) {
	return 0, false
}

func platformDynamicMemoryLimit() (uint64, bool, bool) {
	return 0, false, false
}
