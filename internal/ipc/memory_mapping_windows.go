//go:build windows

package ipc

import (
	"errors"

	"golang.org/x/sys/windows"
)

func mapMemory(descriptor MemoryMapping) (memoryMapping, error) {
	shmSrc, err := parseWinHandle(descriptor.Handle)
	if err != nil || descriptor.ProcessID == 0 || descriptor.FD != 0 {
		return memoryMapping{}, errors.New("invalid shared memory descriptor")
	}
	process, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE, false, descriptor.ProcessID)
	if err != nil {
		return memoryMapping{}, err
	}
	defer windows.CloseHandle(process)

	shm, err := mapDuplicatedShm(process, shmSrc, MemoryCapacity)
	if err != nil {
		return memoryMapping{}, err
	}
	// The native arena uses SEC_RESERVE. Commit control words independently of
	// memory slots, including when an older peer did not prepare the header.
	if err := shm.commitRange(0, MemoryHeaderSize); err != nil {
		_ = shm.unmap()
		return memoryMapping{}, err
	}
	return memoryMapping{
		data: shm.data,
		commitSlot: func(slot int) error {
			// Commit the whole slot: readers validate ranges against its capacity,
			// while the publication word carries only the generation, not length.
			return shm.commitRange(MemoryHeaderSize+slot*MemorySlotSize, MemorySlotSize)
		},
		unmap: shm.unmap,
	}, nil
}
