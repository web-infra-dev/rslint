//go:build windows

package ipc

import (
	"errors"
	"io"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

type rpcMapping struct {
	data          []byte
	waitDoorbell  func() error
	ringGoToNode  func()
	closeDoorbell func()
	unmap         func() error
}

func mapRpc(descriptor RpcMapping) (rpcMapping, error) {
	if descriptor.Version != RpcVersion ||
		descriptor.FD != 0 ||
		descriptor.DoorbellFD != 0 ||
		descriptor.ProcessID == 0 {
		return rpcMapping{}, errors.New("invalid RPC shared memory descriptor")
	}
	shmSrc, err := parseWinHandle(descriptor.Handle)
	if err != nil {
		return rpcMapping{}, err
	}
	nodeToGoSrc, err := parseWinHandle(descriptor.NodeToGoEvent)
	if err != nil {
		return rpcMapping{}, err
	}
	goToNodeSrc, err := parseWinHandle(descriptor.GoToNodeEvent)
	if err != nil {
		return rpcMapping{}, err
	}

	// Keep the parent process handle open with SYNCHRONIZE so abrupt parent death
	// wakes WaitForMultipleObjects immediately just like Unix socketpair EOF.
	process, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE|windows.SYNCHRONIZE, false, descriptor.ProcessID)
	if err != nil {
		return rpcMapping{}, err
	}
	var nodeToGo, goToNode, closeEvent windows.Handle
	var shm shmMapping
	success := false
	defer func() {
		if success {
			return
		}
		if shm.unmap != nil {
			_ = shm.unmap()
		}
		if closeEvent != 0 {
			_ = windows.CloseHandle(closeEvent)
		}
		if goToNode != 0 {
			_ = windows.CloseHandle(goToNode)
		}
		if nodeToGo != 0 {
			_ = windows.CloseHandle(nodeToGo)
		}
		_ = windows.CloseHandle(process)
	}()

	shm, err = mapDuplicatedShm(process, shmSrc, RpcCapacity)
	if err != nil {
		return rpcMapping{}, err
	}
	if err := shm.verifyCommittedReadWrite(); err != nil {
		return rpcMapping{}, err
	}
	if atomic.LoadUint32((*uint32)(unsafe.Pointer(&shm.data[rpcGlobalMagicOff]))) != RpcMagic {
		return rpcMapping{}, errors.New("invalid RPC shared memory magic")
	}

	nodeToGo, err = duplicateProcessHandle(process, nodeToGoSrc, windows.SYNCHRONIZE|windows.EVENT_MODIFY_STATE)
	if err != nil {
		return rpcMapping{}, err
	}
	goToNode, err = duplicateProcessHandle(process, goToNodeSrc, windows.EVENT_MODIFY_STATE)
	if err != nil {
		return rpcMapping{}, err
	}

	closeEvent, err = windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return rpcMapping{}, err
	}

	success = true
	waitHandles := []windows.Handle{nodeToGo, closeEvent, process}
	return rpcMapping{
		data: shm.data,
		waitDoorbell: func() error {
			event, err := windows.WaitForMultipleObjects(waitHandles, false, windows.INFINITE)
			if err != nil {
				return err
			}
			if event == windows.WAIT_OBJECT_0 {
				return nil
			}
			return io.EOF
		},
		ringGoToNode: func() {
			_ = windows.SetEvent(goToNode)
		},
		closeDoorbell: func() {
			_ = windows.SetEvent(closeEvent)
		},
		unmap: func() error {
			_ = windows.SetEvent(closeEvent)
			err := shm.unmap()
			_ = windows.CloseHandle(closeEvent)
			_ = windows.CloseHandle(goToNode)
			_ = windows.CloseHandle(nodeToGo)
			_ = windows.CloseHandle(process)
			return err
		},
	}, nil
}
