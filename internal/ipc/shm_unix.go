//go:build darwin || linux

package ipc

import (
	"errors"

	"golang.org/x/sys/unix"
)

type shmMapping struct {
	data  []byte
	unmap func() error
}

// mapInheritedShm validates, maps, and always closes a protocol-owned inherited
// shared-memory descriptor with capacity bytes of PROT_READ|PROT_WRITE storage.
// Callers must verify fd equals their fixed protocol descriptor before calling
// this helper so arbitrary file descriptors are never closed.
func mapInheritedShm(fd int, capacity int) (shmMapping, error) {
	if fd < 0 {
		return shmMapping{}, errors.New("invalid shared memory descriptor")
	}
	defer unix.Close(fd)
	if capacity <= 0 {
		return shmMapping{}, errors.New("invalid shared memory capacity")
	}

	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return shmMapping{}, err
	}
	// Darwin rounds POSIX shared objects up to the host page size. Only map
	// the protocol capacity, permitting that unused extra tail.
	if stat.Size < int64(capacity) {
		return shmMapping{}, errors.New("invalid shared memory mapping size")
	}
	data, err := unix.Mmap(fd, 0, capacity, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return shmMapping{}, err
	}
	return shmMapping{
		data:  data,
		unmap: func() error { return unix.Munmap(data) },
	}, nil
}
