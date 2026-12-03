//go:build windows

// cspell:ignore JOBOBJECT ntdll

package utils

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestNestedWindowsJobMemoryLimit(t *testing.T) {
	if os.Getenv("RSLINT_TEST_NESTED_JOB_CHILD") == "1" {
		limit, ok := platformDynamicMemoryLimitBytes()
		if !ok {
			fmt.Println("unknown")
			os.Exit(2)
		}
		fmt.Println(limit)
		return
	}

	outerLimit := uint64(2) << 30
	if ambient, ok := platformDynamicMemoryLimitBytes(); ok && ambient > 0 && ambient <= outerLimit {
		if ambient < 256<<20 {
			t.Skipf("ambient Windows commit/job limit (%d bytes) too small for tighter nested job probe", ambient)
		}
		outerLimit = ambient / 2
	}
	outerJob, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatalf("CreateJobObject(outer): %v", err)
	}
	defer func() { _ = windows.CloseHandle(outerJob) }()

	var outerInfo windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	outerInfo.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY
	outerInfo.ProcessMemoryLimit = uintptr(outerLimit)
	if _, err := windows.SetInformationJobObject(
		outerJob,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&outerInfo)),
		uint32(unsafe.Sizeof(outerInfo)),
	); err != nil {
		t.Fatalf("SetInformationJobObject(outer): %v", err)
	}

	innerJob, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatalf("CreateJobObject(inner): %v", err)
	}
	defer func() { _ = windows.CloseHandle(innerJob) }()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestNestedWindowsJobMemoryLimit$")
	cmd.Env = append(os.Environ(), "RSLINT_TEST_NESTED_JOB_CHILD=1")

	// Start suspended via SysProcAttr CreationFlags so the child enters the
	// capped outer job first and then the uncapped immediate inner job.
	var stdout strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stdout
	cmd.SysProcAttr = &windows.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	if err := cmd.Start(); err != nil {
		t.Fatalf("cmd.Start: %v", err)
	}
	procHandle, err := windows.OpenProcess(
		windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_SUSPEND_RESUME,
		false,
		uint32(cmd.Process.Pid),
	)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("OpenProcess: %v", err)
	}
	defer func() { _ = windows.CloseHandle(procHandle) }()

	if err := windows.AssignProcessToJobObject(outerJob, procHandle); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Skipf("AssignProcessToJobObject(outer) unavailable in current job environment: %v", err)
	}
	if err := windows.AssignProcessToJobObject(innerJob, procHandle); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("AssignProcessToJobObject(inner): %v", err)
	}

	ntdll := windows.NewLazySystemDLL("ntdll.dll")
	r1, _, _ := ntdll.NewProc("NtResumeProcess").Call(uintptr(procHandle))
	if r1 != 0 {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("NtResumeProcess failed: status=%#x", r1)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child failed: %v\noutput: %s", err, stdout.String())
	}

	lines := strings.Fields(stdout.String())
	if len(lines) == 0 {
		t.Fatalf("empty child output")
	}
	got, err := strconv.ParseUint(lines[0], 10, 64)
	if err != nil {
		t.Fatalf("parse child limit %q: %v", lines[0], err)
	}
	if got == 0 || got > outerLimit {
		t.Fatalf("nested job platformDynamicMemoryLimitBytes() = %d, want in (0, %d]", got, outerLimit)
	}
}
