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

const jobProbePrefix = "JOB_PROBE "

func TestWindowsJobMemoryLimit(t *testing.T) {
	if os.Getenv("RSLINT_TEST_JOB_CHILD") == "1" {
		limit, ok, unresolved := platformDynamicMemoryLimit()
		if !ok {
			fmt.Println("unknown")
			os.Exit(2)
		}
		fmt.Printf("%s%d %t\n", jobProbePrefix, limit, unresolved)
		return
	}

	jobLimit := uint64(2) << 30
	if ambient, ok := platformDynamicMemoryLimitBytes(); ok && ambient > 0 && ambient <= jobLimit {
		if ambient < 256<<20 {
			t.Skipf("ambient Windows commit/job limit (%d bytes) too small for tighter job probe", ambient)
		}
		jobLimit = (ambient / 2) &^ (1<<20 - 1)
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatalf("CreateJobObject: %v", err)
	}
	defer func() { _ = windows.CloseHandle(job) }()

	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY
	info.ProcessMemoryLimit = uintptr(jobLimit)
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		t.Fatalf("SetInformationJobObject: %v", err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestWindowsJobMemoryLimit$")
	cmd.Env = append(os.Environ(), "RSLINT_TEST_JOB_CHILD=1")

	// Start suspended so the child enters the capped immediate Job Object before
	// probing platformDynamicMemoryLimit.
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

	if err := windows.AssignProcessToJobObject(job, procHandle); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Skipf("AssignProcessToJobObject unavailable in current job environment: %v", err)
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

	var (
		got        uint64
		unresolved bool
		found      bool
	)
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		line = strings.Trim(line, " \t\r\n")
		rest, ok := strings.CutPrefix(line, jobProbePrefix)
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) != 2 {
			t.Fatalf("malformed child probe line %q", line)
		}
		var err error
		got, err = strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			t.Fatalf("parse child limit %q: %v", fields[0], err)
		}
		unresolved, err = strconv.ParseBool(fields[1])
		if err != nil {
			t.Fatalf("parse child unresolved %q: %v", fields[1], err)
		}
		found = true
		break
	}
	if !found {
		t.Fatalf("missing child probe output in:\n%s", stdout.String())
	}
	if got == 0 || got > jobLimit || unresolved {
		t.Fatalf("immediate job platformDynamicMemoryLimit() = (%d, true, %v), want limit in (0, %d] and unresolved=false", got, unresolved, jobLimit)
	}
}
