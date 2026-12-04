//go:build windows

// Share an estimated memory budget across Windows Go tools over loopback TCP
// while keeping per-invocation command lines within Windows CreateProcess limits.
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	mib                        = 1024 * 1024
	maxRequestBytes            = 16384
	maxWindowsCommandLineChars = 24000
	memorySampleInterval       = 250 * time.Millisecond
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
	kernel32DLL              = syscall.NewLazyDLL("kernel32.dll")
	procGlobalMemoryStatusEx = kernel32DLL.NewProc("GlobalMemoryStatusEx")
)

func queryMemoryStatus() (memoryStatusEx, bool) {
	if err := procGlobalMemoryStatusEx.Find(); err != nil {
		return memoryStatusEx{}, false
	}
	var ms memoryStatusEx
	ms.length = uint32(unsafe.Sizeof(ms))
	r1, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms)))
	return ms, r1 != 0
}

type schedulerEndpoint struct {
	Addr  string `json:"addr"`
	Token string `json:"token"`
}

type leaseRequest struct {
	Kind       string `json:"kind"`
	InputBytes int64  `json:"inputBytes"`
	Token      string `json:"token"`
}

type schedulerStats struct {
	Grants                 int   `json:"grants"`
	Links                  int   `json:"links"`
	OversizedLinks         int   `json:"oversized_links"`
	MaxReservedMiB         int64 `json:"max_reserved_mib"`
	MaxConcurrentProcesses int   `json:"max_concurrent_processes"`
	MaxConcurrentLinks     int   `json:"max_concurrent_links"`
	MaxLinkEstimateMiB     int64 `json:"max_link_estimate_mib"`
	WaitMs                 int64 `json:"wait_ms"`
	ToolWaitMs             int64 `json:"tool_wait_ms"`
	LinkWaitMs             int64 `json:"link_wait_ms"`
	OversizedWaitMs        int64 `json:"oversized_wait_ms"`
	TestWaitMs             int64 `json:"test_wait_ms"`
	PeakUsedPhysMiB        int64 `json:"oversized_peak_used_phys_mib,omitempty"`
	MinAvailPhysMiB        int64 `json:"oversized_min_avail_phys_mib,omitempty"`
	PeakUsedPageFileMiB    int64 `json:"oversized_peak_used_pagefile_mib,omitempty"`
	MemorySamples          int   `json:"oversized_memory_samples,omitempty"`
}

type leaseEntry struct {
	kind        string
	oversized   bool
	estimateMiB int64
	reservedMiB int64
	queuedAt    time.Time
	active      bool
	granted     chan struct{}
}

type scheduler struct {
	budgetMiB int64
	slotMiB   int64
	token     string
	listener  net.Listener
	memWake   chan struct{}
	memStop   chan struct{}

	mu                   sync.Mutex
	closed               bool
	conns                map[net.Conn]struct{}
	normalQueue          []*leaseEntry
	oversizedQueue       []*leaseEntry
	testQueue            []*leaseEntry
	used                 int64
	active               int
	activeLinks          int
	activeOversizedLinks int
	stats                schedulerStats
	wg                   sync.WaitGroup
}

func estimateLinkMemoryMiB(inputBytes, slotMiB int64) int64 {
	var inputMiB int64
	if inputBytes > 0 {
		inputMiB = (inputBytes + mib - 1) / mib
	}
	// Observed linker overhead reached 991 MiB for small inputs and 18.3% for
	// large inputs. Leave room above both without stacking the full process slot
	// on top of every archive. These reservations are estimates, not hard limits.
	overheadMiB := max(int64(1536), (inputMiB+3)/4)
	return max(slotMiB, inputMiB+overheadMiB)
}

func linkerInputBytes(args []string) (int64, error) {
	configPath := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "-importcfg" && i+1 < len(args) {
			configPath = args[i+1]
			break
		}
		if rest, ok := strings.CutPrefix(args[i], "-importcfg="); ok {
			configPath = rest
			break
		}
	}
	if configPath == "" {
		return 0, errors.New("linker invocation has no import configuration")
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return 0, fmt.Errorf("read linker importcfg: %w", err)
	}
	files := map[string]struct{}{}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		rest, ok := strings.CutPrefix(line, "packagefile ")
		if !ok {
			continue
		}
		pkg, filePath, ok := strings.Cut(rest, "=")
		if !ok || pkg == "" || filePath == "" {
			continue
		}
		files[filePath] = struct{}{}
	}
	// cmd/go places the main archive last. Cached archives have no .a suffix.
	if len(args) == 0 {
		return 0, errors.New("linker invocation has no main archive")
	}
	mainArchive := args[len(args)-1]
	if mainArchive == "" || strings.HasPrefix(mainArchive, "-") {
		return 0, errors.New("linker invocation has no main archive")
	}
	files[mainArchive] = struct{}{}

	var total int64
	for filePath := range files {
		info, err := os.Stat(filePath)
		if err != nil {
			return 0, fmt.Errorf("stat linker input %s: %w", filePath, err)
		}
		total += info.Size()
	}
	return total, nil
}

func newScheduler(budgetMiB, slotMiB int64) (*scheduler, error) {
	if budgetMiB < 1 || slotMiB < 1 {
		return nil, errors.New("expected positive integer memory budgets")
	}
	var tokenBytes [24]byte
	if _, err := rand.Read(tokenBytes[:]); err != nil {
		return nil, fmt.Errorf("generate scheduler token: %w", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen on loopback: %w", err)
	}
	s := &scheduler{
		budgetMiB: budgetMiB,
		slotMiB:   slotMiB,
		token:     hex.EncodeToString(tokenBytes[:]),
		listener:  listener,
		memWake:   make(chan struct{}, 1),
		memStop:   make(chan struct{}),
		conns:     map[net.Conn]struct{}{},
	}
	s.wg.Add(2)
	go s.acceptLoop()
	go s.memorySamplerLoop()
	return s, nil
}

func (s *scheduler) memorySamplerLoop() {
	defer s.wg.Done()
	for {
		s.mu.Lock()
		active := s.activeOversizedLinks > 0
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return
		}
		if !active {
			select {
			case <-s.memWake:
			case <-s.memStop:
				return
			}
			continue
		}

		ticker := time.NewTicker(memorySampleInterval)
		for active && !closed {
			select {
			case <-s.memStop:
				ticker.Stop()
				return
			case <-ticker.C:
				ms, ok := queryMemoryStatus()
				s.mu.Lock()
				closed = s.closed
				active = s.activeOversizedLinks > 0
				if ok && active && !closed {
					s.recordMemorySampleLocked(ms)
				}
				s.mu.Unlock()
			}
		}
		ticker.Stop()
	}
}

func (s *scheduler) sampleMemoryLocked() {
	if ms, ok := queryMemoryStatus(); ok {
		s.recordMemorySampleLocked(ms)
	}
}

func (s *scheduler) recordMemorySampleLocked(ms memoryStatusEx) {
	var usedPhysMiB int64
	if ms.totalPhys > ms.availPhys {
		usedPhysMiB = int64((ms.totalPhys - ms.availPhys) / mib)
	}
	availPhysMiB := int64(ms.availPhys / mib)
	var usedPageFileMiB int64
	if ms.totalPageFile > ms.availPageFile {
		usedPageFileMiB = int64((ms.totalPageFile - ms.availPageFile) / mib)
	}
	if s.stats.MemorySamples == 0 {
		s.stats.PeakUsedPhysMiB = usedPhysMiB
		s.stats.MinAvailPhysMiB = availPhysMiB
		s.stats.PeakUsedPageFileMiB = usedPageFileMiB
	} else {
		s.stats.PeakUsedPhysMiB = max(s.stats.PeakUsedPhysMiB, usedPhysMiB)
		s.stats.MinAvailPhysMiB = min(s.stats.MinAvailPhysMiB, availPhysMiB)
		s.stats.PeakUsedPageFileMiB = max(s.stats.PeakUsedPageFileMiB, usedPageFileMiB)
	}
	s.stats.MemorySamples++
}

func (s *scheduler) endpoint() schedulerEndpoint {
	return schedulerEndpoint{
		Addr:  s.listener.Addr().String(),
		Token: s.token,
	}
}

func (s *scheduler) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.conns[conn] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()
		go s.handleConn(conn)
	}
}

func (s *scheduler) handleConn(conn net.Conn) {
	defer s.wg.Done()
	var entry *leaseEntry
	var disconnected chan struct{}
	defer func() {
		_ = conn.Close()
		if disconnected != nil {
			<-disconnected
		}
		s.mu.Lock()
		delete(s.conns, conn)
		if entry != nil {
			if entry.active {
				s.used -= entry.reservedMiB
				s.active--
				if entry.kind == "link" {
					s.activeLinks--
					if entry.oversized {
						s.sampleMemoryLocked()
						s.activeOversizedLinks--
					}
				}
			} else {
				s.removeQueuedLocked(entry)
			}
			s.drainLocked()
		}
		s.mu.Unlock()
	}()

	reader := bufio.NewReader(io.LimitReader(conn, maxRequestBytes+1))
	line, err := reader.ReadString('\n')
	if err != nil || len(line) > maxRequestBytes {
		return
	}
	var req leaseRequest
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		return
	}
	if req.Token != s.token || req.InputBytes < 0 ||
		(req.Kind != "tool" && req.Kind != "link" && req.Kind != "test") {
		return
	}
	estimateMiB := s.slotMiB
	if req.Kind == "link" {
		estimateMiB = estimateLinkMemoryMiB(req.InputBytes, s.slotMiB)
	}
	entry = &leaseEntry{
		kind:        req.Kind,
		oversized:   req.Kind == "link" && estimateMiB > s.budgetMiB,
		estimateMiB: estimateMiB,
		reservedMiB: min(s.budgetMiB, estimateMiB),
		queuedAt:    time.Now(),
		granted:     make(chan struct{}),
	}

	// Detect client disconnect while queued so dead waiters never stall queues.
	disconnected = make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, conn)
		close(disconnected)
	}()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	q := s.queueForEntry(entry)
	*q = append(*q, entry)
	s.drainLocked()
	s.mu.Unlock()

	select {
	case <-entry.granted:
	case <-disconnected:
		return
	}

	if _, err := conn.Write([]byte("ready\n")); err != nil {
		return
	}
	<-disconnected
}

func (s *scheduler) queueForEntry(entry *leaseEntry) *[]*leaseEntry {
	if entry.kind == "test" {
		return &s.testQueue
	}
	if entry.oversized {
		return &s.oversizedQueue
	}
	return &s.normalQueue
}

func popQueue(q *[]*leaseEntry) *leaseEntry {
	entry := (*q)[0]
	(*q)[0] = nil
	*q = (*q)[1:]
	if len(*q) == 0 {
		*q = nil
	}
	return entry
}

func (s *scheduler) removeQueuedLocked(entry *leaseEntry) {
	q := s.queueForEntry(entry)
	if idx := slices.Index(*q, entry); idx >= 0 {
		*q = slices.Delete(*q, idx, idx+1)
		if len(*q) == 0 {
			*q = nil
		}
	}
}

func (s *scheduler) grantLocked(entry *leaseEntry) {
	entry.active = true
	s.used += entry.reservedMiB
	s.active++
	if entry.kind == "link" {
		s.activeLinks++
		if entry.oversized {
			s.activeOversizedLinks++
			s.sampleMemoryLocked()
			select {
			case s.memWake <- struct{}{}:
			default:
			}
		}
	}
	s.stats.Grants++
	waitMs := time.Since(entry.queuedAt).Milliseconds()
	s.stats.WaitMs += waitMs
	switch entry.kind {
	case "tool":
		s.stats.ToolWaitMs += waitMs
	case "link":
		s.stats.Links++
		s.stats.LinkWaitMs += waitMs
		if entry.oversized {
			s.stats.OversizedLinks++
			s.stats.OversizedWaitMs += waitMs
		}
		s.stats.MaxLinkEstimateMiB = max(s.stats.MaxLinkEstimateMiB, entry.estimateMiB)
	case "test":
		s.stats.TestWaitMs += waitMs
	}
	s.stats.MaxReservedMiB = max(s.stats.MaxReservedMiB, s.used)
	s.stats.MaxConcurrentProcesses = max(s.stats.MaxConcurrentProcesses, s.active)
	s.stats.MaxConcurrentLinks = max(s.stats.MaxConcurrentLinks, s.activeLinks)
	close(entry.granted)
}

func (s *scheduler) drainLocked() {
	if s.closed {
		return
	}
	// Grant compilers and non-oversized linkers first so fast tools are not
	// head-of-line blocked behind an oversized linker waiting for active work.
	for len(s.normalQueue) > 0 && s.used+s.normalQueue[0].reservedMiB <= s.budgetMiB {
		s.grantLocked(popQueue(&s.normalQueue))
	}
	// If a non-oversized linker at the front of normalQueue is waiting for
	// active work to free enough budget, hold new tests so they cannot keep
	// consuming freed slots and starve that linker.
	if len(s.normalQueue) > 0 {
		return
	}
	// An oversized linker (estimate > budget) must run alone. While one is
	// queued, pause new test executions so active work drains to zero without
	// delaying or starving the waiting link.
	if len(s.oversizedQueue) > 0 {
		if s.used == 0 {
			s.grantLocked(popQueue(&s.oversizedQueue))
		}
		return
	}
	for len(s.testQueue) > 0 && s.used+s.testQueue[0].reservedMiB <= s.budgetMiB {
		s.grantLocked(popQueue(&s.testQueue))
	}
}

func (s *scheduler) snapshotStats() schedulerStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

func (s *scheduler) close() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.memStop)
	}
	s.normalQueue = nil
	s.oversizedQueue = nil
	s.testQueue = nil
	conns := make([]net.Conn, 0, len(s.conns))
	for conn := range s.conns {
		conns = append(conns, conn)
	}
	s.mu.Unlock()

	_ = s.listener.Close()
	for _, conn := range conns {
		_ = conn.Close()
	}
	s.wg.Wait()
}

func acquireLease(endpoint schedulerEndpoint, kind string, inputBytes int64) (net.Conn, error) {
	conn, err := net.Dial("tcp", endpoint.Addr)
	if err != nil {
		return nil, fmt.Errorf("connect to Go memory scheduler: %w", err)
	}
	payload, err := json.Marshal(leaseRequest{
		Kind:       kind,
		InputBytes: inputBytes,
		Token:      endpoint.Token,
	})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	payload = append(payload, '\n')
	if _, err := conn.Write(payload); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("send lease request: %w", err)
	}
	reader := bufio.NewReader(conn)
	resp, err := reader.ReadString('\n')
	if err != nil || resp != "ready\n" {
		_ = conn.Close()
		return nil, errors.New("Go memory scheduler disconnected before granting memory")
	}
	return conn, nil
}

func executeChild(command string, args []string, extraEnv []string, lease net.Conn) int {
	cmd := exec.Command(command, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if lease != nil {
			_ = lease.Close()
		}
		return 1
	}

	var closingLease atomic.Bool
	done := make(chan struct{})
	defer close(done)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			_ = cmd.Process.Kill()
		case <-done:
		}
	}()

	if lease != nil {
		go func() {
			var buf [1]byte
			_, _ = lease.Read(buf[:])
			// A lost coordinator must not leave an unaccounted tool running.
			if !closingLease.Load() {
				_ = cmd.Process.Kill()
			}
		}()
	}

	err := cmd.Wait()
	if lease != nil {
		closingLease.Store(true)
		if tc, ok := lease.(*net.TCPConn); ok {
			// Skip client-side TIME_WAIT on loopback while releasing the
			// server's lease immediately on close.
			_ = tc.SetLinger(0)
		}
		_ = lease.Close()
	}
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if code := exitErr.ExitCode(); code > 0 {
			return code
		}
		return 1
	}
	fmt.Fprintln(os.Stderr, err)
	return 1
}

func readTargetsFile(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var targets []string
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			targets = append(targets, line)
		}
	}
	if len(targets) == 0 {
		return nil, errors.New("no Go packages selected for testing")
	}
	return targets, nil
}

func chunkTargets(baseArgs, targets []string, maxChars int) ([][]string, error) {
	if len(targets) == 0 {
		return nil, errors.New("no Go packages selected for testing")
	}
	baseLen := 2 // "go"
	for _, arg := range baseArgs {
		baseLen += 1 + len(arg) + 2
	}
	if baseLen >= maxChars {
		return nil, fmt.Errorf("base Go command exceeds %d characters", maxChars)
	}
	var chunks [][]string
	var current []string
	currentLen := baseLen
	for _, target := range targets {
		needed := 1 + len(target) + 2
		if baseLen+needed > maxChars {
			return nil, fmt.Errorf("target %q exceeds command-line budget", target)
		}
		if len(current) > 0 && currentLen+needed > maxChars {
			chunks = append(chunks, current)
			current = nil
			currentLen = baseLen
		}
		current = append(current, target)
		currentLen += needed
	}
	if len(current) > 0 {
		chunks = append(chunks, current)
	}
	return chunks, nil
}

func runToolOrExec(mode string, args []string) (int, error) {
	if len(args) < 1 {
		return 1, fmt.Errorf("usage: windows_go_tools %s <tool> [args...]", mode)
	}
	tool := args[0]
	toolArgs := args[1:]
	// Tool version queries participate in Go's build cache identity. Forward
	// their output unchanged and never turn a version probe into a link job.
	if mode == "tool" && slices.Contains(toolArgs, "-V=full") {
		return executeChild(tool, toolArgs, nil, nil), nil
	}

	rawEndpoint := os.Getenv("RSLINT_GO_SCHEDULER")
	if rawEndpoint == "" {
		return 1, errors.New("missing RSLINT_GO_SCHEDULER environment variable")
	}
	var endpoint schedulerEndpoint
	if err := json.Unmarshal([]byte(rawEndpoint), &endpoint); err != nil {
		return 1, fmt.Errorf("invalid RSLINT_GO_SCHEDULER: %w", err)
	}

	kind := "tool"
	if mode == "exec" {
		kind = "test"
	} else {
		base := strings.ToLower(filepath.Base(tool))
		if base == "link" || base == "link.exe" {
			kind = "link"
		}
	}

	var inputBytes int64
	if kind == "link" {
		var err error
		inputBytes, err = linkerInputBytes(toolArgs)
		if err != nil {
			return 1, err
		}
	}
	lease, err := acquireLease(endpoint, kind, inputBytes)
	if err != nil {
		return 1, err
	}
	return executeChild(tool, toolArgs, nil, lease), nil
}

func runCoordinator(args []string) (int, error) {
	if len(args) < 3 {
		return 1, errors.New("usage: windows_go_tools run <budgetMiB> <cpu> <build|test> [--targets-file <path>] [goArgs...]")
	}
	budget, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || budget < 0 {
		return 1, errors.New("invalid memory budget")
	}
	cpu, err := strconv.ParseInt(args[1], 10, 64)
	if err != nil || cpu < 1 {
		return 1, errors.New("invalid CPU parallelism")
	}
	command := args[2]
	if command != "build" && command != "test" {
		return 1, errors.New("only Go build and test are supported")
	}

	rest := args[3:]
	var targetsFile string
	var goArgs []string
	for i := 0; i < len(rest); i++ {
		if rest[i] == "--targets-file" {
			if i+1 >= len(rest) || rest[i+1] == "" {
				return 1, errors.New("missing path after --targets-file")
			}
			targetsFile = rest[i+1]
			i++
			continue
		}
		if restPath, ok := strings.CutPrefix(rest[i], "--targets-file="); ok {
			if restPath == "" {
				return 1, errors.New("missing path after --targets-file=")
			}
			targetsFile = restPath
			continue
		}
		goArgs = append(goArgs, rest[i])
	}

	var flags []string
	if budget > 0 {
		exePath, err := os.Executable()
		if err != nil {
			return 1, fmt.Errorf("resolve wrapper executable: %w", err)
		}
		// Go's quoted.Split strips quotes without interpreting backslash escapes.
		if strings.Contains(exePath, `"`) {
			return 1, errors.New("unsupported quote in tool wrapper path")
		}
		wrapper := `"` + exePath + `"`
		flags = append(flags, fmt.Sprintf("-toolexec=%s tool", wrapper))
		if command == "test" {
			flags = append(flags, fmt.Sprintf("-exec=%s exec", wrapper))
		}
	}

	baseArgs := make([]string, 0, 1+len(flags)+len(goArgs))
	baseArgs = append(baseArgs, command)
	baseArgs = append(baseArgs, flags...)
	baseArgs = append(baseArgs, goArgs...)

	var targetChunks [][]string
	if targetsFile != "" {
		targets, err := readTargetsFile(targetsFile)
		if err != nil {
			return 1, err
		}
		targetChunks, err = chunkTargets(baseArgs, targets, maxWindowsCommandLineChars)
		if err != nil {
			return 1, err
		}
	} else {
		targetChunks = [][]string{nil}
	}

	// Stop launching new chunks if the coordinator itself is interrupted, while
	// continuing across chunks on ordinary test failures so later chunks are
	// not hidden behind an earlier chunk's failure.
	var interrupted atomic.Bool
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	sigDone := make(chan struct{})
	defer close(sigDone)
	go func() {
		select {
		case <-sigCh:
			interrupted.Store(true)
		case <-sigDone:
		}
	}()

	// Missing memory quotas preserve the ordinary go command and its flags.
	if budget == 0 {
		exitCode := 0
		for _, chunk := range targetChunks {
			if interrupted.Load() {
				if exitCode == 0 {
					exitCode = 1
				}
				break
			}
			cmdArgs := append(append([]string(nil), baseArgs...), chunk...)
			if code := executeChild("go", cmdArgs, nil, nil); code != 0 && exitCode == 0 {
				exitCode = code
			}
		}
		return exitCode, nil
	}

	slotMiB := max(int64(1), budget/cpu)
	coordinator, err := newScheduler(budget, slotMiB)
	if err != nil {
		return 1, err
	}
	defer coordinator.close()

	endpointJSON, err := json.Marshal(coordinator.endpoint())
	if err != nil {
		return 1, err
	}
	extraEnv := []string{"RSLINT_GO_SCHEDULER=" + string(endpointJSON)}

	exitCode := 0
	for _, chunk := range targetChunks {
		if interrupted.Load() {
			if exitCode == 0 {
				exitCode = 1
			}
			break
		}
		cmdArgs := make([]string, 0, len(baseArgs)+len(chunk))
		cmdArgs = append(cmdArgs, baseArgs...)
		cmdArgs = append(cmdArgs, chunk...)
		if code := executeChild("go", cmdArgs, extraEnv, nil); code != 0 && exitCode == 0 {
			exitCode = code
		}
	}

	coordinator.close()
	stats := coordinator.snapshotStats()
	summary, _ := json.Marshal(struct {
		Phase     string `json:"phase"`
		Transport string `json:"transport"`
		BudgetMiB int64  `json:"budget_mib"`
		SlotMiB   int64  `json:"slot_mib"`
		Chunks    int    `json:"chunks"`
		schedulerStats
		ExitCode int `json:"exit_code"`
	}{
		Phase:          command,
		Transport:      "tcp-loopback",
		BudgetMiB:      budget,
		SlotMiB:        slotMiB,
		Chunks:         len(targetChunks),
		schedulerStats: stats,
		ExitCode:       exitCode,
	})
	fmt.Printf("Windows Go scheduler: %s\n", summary)
	return exitCode, nil
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "expected run, tool, or exec")
		os.Exit(1)
	}
	mode := os.Args[1]
	args := os.Args[2:]
	var (
		code int
		err  error
	)
	switch mode {
	case "tool", "exec":
		code, err = runToolOrExec(mode, args)
	case "run":
		code, err = runCoordinator(args)
	default:
		err = errors.New("expected run, tool, or exec")
		code = 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}
