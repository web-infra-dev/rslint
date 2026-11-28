//go:build darwin || linux

package ipc

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func assertFDClosed(t *testing.T, fd int, orig unix.Stat_t) {
	t.Helper()
	var got unix.Stat_t
	err := unix.Fstat(fd, &got)
	if errors.Is(err, unix.EBADF) {
		return
	}
	if err == nil && got.Dev == orig.Dev && got.Ino == orig.Ino {
		_ = unix.Close(fd)
		t.Fatalf("expected fd %d to be closed, but it still refers to the original inode (%d:%d)", fd, orig.Dev, orig.Ino)
	}
}

func TestMapInheritedShmValidatesSizeMapsAndClosesFD(t *testing.T) {
	// 1. Undersized file must fail and still close the passed descriptor.
	smallFile, err := os.CreateTemp(t.TempDir(), "rslint-shm-small-")
	if err != nil {
		t.Fatal(err)
	}
	var smallStat unix.Stat_t
	if err := unix.Fstat(int(smallFile.Fd()), &smallStat); err != nil {
		smallFile.Close()
		t.Fatal(err)
	}
	smallDup, err := unix.Dup(int(smallFile.Fd()))
	if err != nil {
		smallFile.Close()
		t.Fatal(err)
	}
	smallFile.Close()

	if _, err := mapInheritedShm(smallDup, 4096); err == nil {
		t.Fatal("expected undersized shared memory mapping to fail")
	}
	assertFDClosed(t, smallDup, smallStat)

	// 2. Non-positive capacity with valid fd must fail and still close fd.
	zeroCapFile, err := os.CreateTemp(t.TempDir(), "rslint-shm-zero-cap-")
	if err != nil {
		t.Fatal(err)
	}
	var zeroStat unix.Stat_t
	if err := unix.Fstat(int(zeroCapFile.Fd()), &zeroStat); err != nil {
		zeroCapFile.Close()
		t.Fatal(err)
	}
	zeroDup, err := unix.Dup(int(zeroCapFile.Fd()))
	if err != nil {
		zeroCapFile.Close()
		t.Fatal(err)
	}
	zeroCapFile.Close()

	if _, err := mapInheritedShm(zeroDup, 0); err == nil {
		t.Fatal("expected zero-capacity shared memory mapping to fail")
	}
	assertFDClosed(t, zeroDup, zeroStat)

	// 3. Valid file maps PROT_READ|PROT_WRITE, closes passed fd, and shares bytes.
	f, err := os.CreateTemp(t.TempDir(), "rslint-shm-ok-")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(4096); err != nil {
		t.Fatal(err)
	}
	var okStat unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &okStat); err != nil {
		t.Fatal(err)
	}
	dupFD, err := unix.Dup(int(f.Fd()))
	if err != nil {
		t.Fatal(err)
	}

	m, err := mapInheritedShm(dupFD, 4096)
	if err != nil {
		t.Fatalf("mapInheritedShm failed: %v", err)
	}
	defer func() { _ = m.unmap() }()

	assertFDClosed(t, dupFD, okStat)
	want := []byte("shared-shm-primitive-check")
	copy(m.data[32:], want)

	peer, err := unix.Mmap(int(f.Fd()), 0, 4096, unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		t.Fatalf("peer mmap failed: %v", err)
	}
	defer func() { _ = unix.Munmap(peer) }()
	if !bytes.Equal(peer[32:32+len(want)], want) {
		t.Fatalf("peer mapping saw %q, want %q", peer[32:32+len(want)], want)
	}
}
