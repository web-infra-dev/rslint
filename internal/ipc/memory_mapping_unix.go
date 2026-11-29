//go:build darwin || linux

package ipc

import "errors"

func mapMemory(descriptor MemoryMapping) (memoryMapping, error) {
	// Only the protocol's inherited descriptor belongs to this transport.
	// Never close an arbitrary descriptor supplied in malformed init data.
	if descriptor.FD != MemoryInheritedFD || descriptor.Handle != "" || descriptor.ProcessID != 0 {
		return memoryMapping{}, errors.New("invalid shared memory descriptor")
	}
	shm, err := mapInheritedShm(MemoryInheritedFD, MemoryCapacity)
	if err != nil {
		return memoryMapping{}, err
	}
	return memoryMapping{data: shm.data, unmap: shm.unmap}, nil
}
