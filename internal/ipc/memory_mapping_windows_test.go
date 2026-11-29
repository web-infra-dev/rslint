// cspell:words READWRITE
package ipc

import (
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestPoolWindowsCommitsOnlyUsedSlots(t *testing.T) {
	// SEC_RESERVE matches the native arena. RSS cannot detect eager pagefile
	// commitment, so inspect the section's actual page states instead.
	const secReserve = 0x04000000
	handle, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE|secReserve, 0, MemoryCapacity, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	view, err := windows.MapViewOfFile(handle, windows.FILE_MAP_READ, 0, 0, MemoryCapacity)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.UnmapViewOfFile(view)
	state := func(offset int) uint32 {
		t.Helper()
		var info windows.MemoryBasicInformation
		if err := windows.VirtualQuery(view+uintptr(offset), &info, unsafe.Sizeof(info)); err != nil {
			t.Fatal(err)
		}
		return info.State
	}
	pool, err := openMemoryPool(MemoryMapping{Version: MemoryVersion, Handle: strconv.FormatUint(uint64(handle), 10), ProcessID: uint32(os.Getpid())})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.close()
	if state(0) != windows.MEM_COMMIT || state(MemoryHeaderSize+MemorySlotSize/2) != windows.MEM_RESERVE {
		t.Fatal("opening the mapping committed unused memory pages")
	}
	text := "snapshot 😀"
	batches, _ := pool.store([]Attachment{Text(text)})
	if len(batches) != 1 {
		t.Fatal("could not commit the memory slot")
	}
	if state(MemoryHeaderSize+MemorySlotSize/2) != windows.MEM_COMMIT || state(MemoryHeaderSize+MemorySlotSize+MemorySlotSize/2) != windows.MEM_RESERVE {
		t.Fatal("memory backing was not committed one slot at a time")
	}
	// A second, read-only view must see both publication and exact attachment bytes.
	viewData := winViewSlice(view, MemoryCapacity)
	if got := atomic.LoadUint32((*uint32)(unsafe.Pointer(&viewData[0]))); got != batches[0].Generation {
		t.Fatalf("publication was not shared: %d", got)
	}
	bytes := viewData[MemoryHeaderSize : MemoryHeaderSize+len(text)]
	if string(bytes) != text {
		t.Fatalf("snapshot was not shared: %q", bytes)
	}
	pool.release(batches)
	if next, _ := pool.store([]Attachment{Text("next")}); len(next) != 1 || state(MemoryHeaderSize+MemorySlotSize+MemorySlotSize/2) != windows.MEM_RESERVE {
		t.Fatal("reuse committed another slot")
	}
}

func TestMapRpcWindowsVerifyCommittedReadWrite(t *testing.T) {
	if _, err := parseWinHandle(strconv.FormatUint(uint64(windows.InvalidHandle), 10)); err == nil {
		t.Fatal("expected parseWinHandle to reject InvalidHandle")
	}

	nodeToGo, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(nodeToGo)
	goToNode, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(goToNode)

	pid := uint32(os.Getpid())
	nodeToGoRaw := strconv.FormatUint(uint64(nodeToGo), 10)
	goToNodeRaw := strconv.FormatUint(uint64(goToNode), 10)

	// 1. A SEC_RESERVE section with only page 0 committed (even with valid RpcMagic)
	//    and trailing pages still MEM_RESERVE must be rejected before mapRpc succeeds.
	const secReserve = 0x04000000
	partialHandle, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE|secReserve, 0, RpcCapacity, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(partialHandle)
	partialView, err := windows.MapViewOfFile(partialHandle, windows.FILE_MAP_WRITE, 0, 0, RpcHeaderSize)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.UnmapViewOfFile(partialView)
	if _, err := windows.VirtualAlloc(partialView, RpcHeaderSize, windows.MEM_COMMIT, windows.PAGE_READWRITE); err != nil {
		t.Fatal(err)
	}
	partialData := winViewSlice(partialView, RpcHeaderSize)
	atomic.StoreUint32((*uint32)(unsafe.Pointer(&partialData[rpcGlobalMagicOff])), RpcMagic)

	_, err = mapRpc(RpcMapping{
		Version:       RpcVersion,
		Handle:        strconv.FormatUint(uint64(partialHandle), 10),
		NodeToGoEvent: nodeToGoRaw,
		GoToNodeEvent: goToNodeRaw,
		ProcessID:     pid,
	})
	if err == nil || !strings.Contains(err.Error(), "not committed read-write") {
		t.Fatalf("expected partially committed RPC section to fail commit verification, got err=%v", err)
	}

	// 2. A fully committed PAGE_READWRITE section with valid RpcMagic succeeds.
	fullHandle, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE, 0, RpcCapacity, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(fullHandle)
	fullView, err := windows.MapViewOfFile(fullHandle, windows.FILE_MAP_WRITE, 0, 0, RpcCapacity)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.UnmapViewOfFile(fullView)
	fullData := winViewSlice(fullView, RpcCapacity)
	atomic.StoreUint32((*uint32)(unsafe.Pointer(&fullData[rpcGlobalMagicOff])), RpcMagic)

	m, err := mapRpc(RpcMapping{
		Version:       RpcVersion,
		Handle:        strconv.FormatUint(uint64(fullHandle), 10),
		NodeToGoEvent: nodeToGoRaw,
		GoToNodeEvent: goToNodeRaw,
		ProcessID:     pid,
	})
	if err != nil {
		t.Fatalf("expected fully committed RPC section to map cleanly, got err=%v", err)
	}
	if len(m.data) != RpcCapacity {
		_ = m.unmap()
		t.Fatalf("expected mapped length %d, got %d", RpcCapacity, len(m.data))
	}
	if err := m.unmap(); err != nil {
		t.Fatalf("unmap failed: %v", err)
	}
}
