//go:build windows

// cspell:ignore JOBOBJECT unconvert

package sysmem

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

type memoryStatusEx struct {
	length               uint32
	memoryLoad           uint32
	totalPhys            uint64
	availPhys            uint64
	totalPageFile        uint64
	availPageFile        uint64
	totalVirtual         uint64
	availVirtual         uint64
	availExtendedVirtual uint64
}

var (
	modKernel32              = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatusEx = modKernel32.NewProc("GlobalMemoryStatusEx")
)

func queryMemoryStatusEx() (memoryStatusEx, bool) {
	var status memoryStatusEx
	status.length = uint32(unsafe.Sizeof(status))
	r1, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&status)))
	if r1 == 0 {
		return memoryStatusEx{}, false
	}
	return status, true
}

func hostPhysicalMemoryBytes() (uint64, bool) {
	status, ok := queryMemoryStatusEx()
	if !ok || status.totalPhys == 0 {
		return 0, false
	}
	return status.totalPhys, true
}

func queryWindowsJobMemoryLimit() (uint64, bool) {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	err := windows.QueryInformationJobObject(
		0,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
		nil,
	)
	if err != nil {
		return 0, false
	}
	//nolint:unconvert // ProcessMemoryLimit and JobMemoryLimit are uintptr across architectures.
	return parseWindowsJobMemoryLimit(
		info.BasicLimitInformation.LimitFlags,
		uint64(info.ProcessMemoryLimit),
		uint64(info.JobMemoryLimit),
	)
}

func platformDynamicMemoryLimit() (uint64, bool, bool) {
	limit, ok := platformDynamicMemoryLimitBytes()
	return limit, ok, false
}

func platformDynamicMemoryLimitBytes() (uint64, bool) {
	var limit uint64
	found := false
	// memoryStatusEx.totalPageFile reports the commit limit from
	// GlobalMemoryStatusEx; QueryInformationJobObject(0, ...) below adds any
	// explicit limit on the immediate Job Object. Windows does not expose
	// ancestor Job limits across nested Jobs without handles to outer Jobs.
	if status, ok := queryMemoryStatusEx(); ok && status.totalPageFile > 0 {
		limit = status.totalPageFile
		found = true
	}
	if jobLimit, ok := queryWindowsJobMemoryLimit(); ok && (!found || jobLimit < limit) {
		limit = jobLimit
		found = true
	}
	return limit, found
}

func platformContainerMemoryLimit() (uint64, bool, bool) {
	limit, ok := platformContainerMemoryLimitBytes()
	return limit, ok, false
}

func platformContainerMemoryLimitBytes() (uint64, bool) {
	var totalPhys, totalPageFile uint64
	if status, ok := queryMemoryStatusEx(); ok {
		totalPhys = status.totalPhys
		totalPageFile = status.totalPageFile
	}
	jobLimit, hasJobLimit := queryWindowsJobMemoryLimit()
	return resolveWindowsContainerMemoryLimit(totalPhys, totalPageFile, jobLimit, hasJobLimit)
}
