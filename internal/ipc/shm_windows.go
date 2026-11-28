//go:build windows

// cspell:words READWRITE unsafeptr

package ipc

import (
	"errors"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

type shmMapping struct {
	data     []byte
	addr     uintptr
	capacity int
	unmap    func() error
}

func parseWinHandle(raw string) (windows.Handle, error) {
	val, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || val == 0 || uint64(uintptr(val)) != val || windows.Handle(val) == windows.InvalidHandle {
		return 0, errors.New("invalid Windows handle")
	}
	return windows.Handle(val), nil
}

func duplicateProcessHandle(process windows.Handle, src windows.Handle, access uint32) (windows.Handle, error) {
	var dst windows.Handle
	if err := windows.DuplicateHandle(process, src, windows.CurrentProcess(), &dst, access, false, 0); err != nil {
		return 0, err
	}
	return dst, nil
}

func winViewSlice(addr uintptr, length int) []byte {
	// Convert the OS-mapped base address without triggering go vet unsafeptr.
	base := *(*unsafe.Pointer)(unsafe.Pointer(&addr))
	return unsafe.Slice((*byte)(base), length)
}

func mapDuplicatedShm(process windows.Handle, src windows.Handle, capacity int) (shmMapping, error) {
	if capacity <= 0 {
		return shmMapping{}, errors.New("invalid shared memory capacity")
	}
	handle, err := duplicateProcessHandle(process, src, windows.FILE_MAP_WRITE)
	if err != nil {
		return shmMapping{}, err
	}
	defer windows.CloseHandle(handle)

	addr, err := windows.MapViewOfFile(handle, windows.FILE_MAP_WRITE, 0, 0, uintptr(capacity))
	if err != nil {
		return shmMapping{}, err
	}
	data := winViewSlice(addr, capacity)
	return shmMapping{
		data:     data,
		addr:     addr,
		capacity: capacity,
		unmap:    func() error { return windows.UnmapViewOfFile(addr) },
	}, nil
}

func (m shmMapping) commitRange(offset, length int) error {
	if offset < 0 || length <= 0 || offset > m.capacity || length > m.capacity-offset {
		return errors.New("invalid shared memory commit range")
	}
	_, err := windows.VirtualAlloc(m.addr+uintptr(offset), uintptr(length), windows.MEM_COMMIT, windows.PAGE_READWRITE)
	return err
}

// verifyCommittedReadWrite ensures every page in [0, capacity) is already
// committed with PAGE_READWRITE before dereferencing mapped memory, preventing
// STATUS_ACCESS_VIOLATION if a malformed descriptor references a SEC_RESERVE
// section.
func (m shmMapping) verifyCommittedReadWrite() error {
	for off := uintptr(0); off < uintptr(m.capacity); {
		var info windows.MemoryBasicInformation
		if err := windows.VirtualQuery(m.addr+off, &info, unsafe.Sizeof(info)); err != nil {
			return err
		}
		if info.State != windows.MEM_COMMIT || info.Protect != windows.PAGE_READWRITE || info.RegionSize == 0 {
			return errors.New("shared memory mapping is not committed read-write")
		}
		if info.RegionSize > uintptr(m.capacity)-off {
			break
		}
		off += info.RegionSize
	}
	return nil
}
