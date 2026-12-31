//go:build linux

// cspell:ignore Statfs Totalram cgroup mountinfo unconvert

package sysmem

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func hostPhysicalMemoryBytes() (uint64, bool) {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil || info.Totalram == 0 {
		return 0, false
	}
	//nolint:unconvert // Totalram and Unit are uint32 on 32-bit Linux architectures.
	return uint64(info.Totalram) * max(1, uint64(info.Unit)), true
}

func platformDynamicMemoryLimit() (uint64, bool, bool) {
	return probeLinuxCgroupMemoryLimit(os.ReadFile, filepath.EvalSymlinks, os.Readlink, isLinuxProcPath, isLinuxCgroupV2Dir)
}

func platformContainerMemoryLimit() (uint64, bool, bool) {
	return platformDynamicMemoryLimit()
}

func isLinuxProcPath(p string) bool {
	var st unix.Statfs_t
	if err := unix.Statfs(p, &st); err != nil {
		return false
	}
	return st.Type == unix.PROC_SUPER_MAGIC
}

func isLinuxCgroupV2Dir(dir string) bool {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return false
	}
	return st.Type == unix.CGROUP2_SUPER_MAGIC
}
