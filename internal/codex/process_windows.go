//go:build windows

package codex

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"
)

const (
	jobObjectExtendedLimitInformationClass = 9
	jobObjectLimitKillOnJobClose           = 0x00002000
	processSetQuota                        = 0x0100
	processTerminate                       = 0x0001
)

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject       = kernel32.NewProc("TerminateJobObject")
)

type jobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectExtendedLimitInformation struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IOInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

type platformProcessState struct {
	mu  sync.Mutex
	job syscall.Handle
}

func configureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func attachProcess(t *processTransport) error {
	jobValue, _, callErr := procCreateJobObjectW.Call(0, 0)
	if jobValue == 0 {
		return windowsCallError("create job object", callErr)
	}
	job := syscall.Handle(jobValue)
	keepJob := false
	defer func() {
		if !keepJob {
			_ = syscall.CloseHandle(job)
		}
	}()

	limits := jobObjectExtendedLimitInformation{}
	limits.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	result, _, callErr := procSetInformationJobObject.Call(
		uintptr(job),
		jobObjectExtendedLimitInformationClass,
		uintptr(unsafe.Pointer(&limits)),
		unsafe.Sizeof(limits),
	)
	if result == 0 {
		return windowsCallError("enable kill-on-close job limit", callErr)
	}

	process, err := syscall.OpenProcess(
		processSetQuota|processTerminate,
		false,
		uint32(t.cmd.Process.Pid),
	)
	if err != nil {
		return fmt.Errorf("open process for job assignment: %w", err)
	}
	defer syscall.CloseHandle(process)

	result, _, callErr = procAssignProcessToJobObject.Call(uintptr(job), uintptr(process))
	if result == 0 {
		return windowsCallError("assign process to kill-on-close job", callErr)
	}

	t.platform.mu.Lock()
	t.platform.job = job
	t.platform.mu.Unlock()
	keepJob = true
	return nil
}

func terminateProcess(t *processTransport) error {
	if t.cmd.Process == nil {
		return nil
	}

	t.platform.mu.Lock()
	job := t.platform.job
	if job != 0 {
		result, _, callErr := procTerminateJobObject.Call(uintptr(job), 1)
		if result != 0 {
			t.platform.mu.Unlock()
			return nil
		}
		t.platform.mu.Unlock()
		jobErr := windowsCallError("terminate job object", callErr)
		if processErr := t.cmd.Process.Kill(); processErr != nil && !errors.Is(processErr, os.ErrProcessDone) {
			return errors.Join(jobErr, fmt.Errorf("kill app-server process: %w", processErr))
		}
		return jobErr
	}
	t.platform.mu.Unlock()

	if err := t.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("kill app-server process: %w", err)
	}
	return nil
}

func releaseProcess(t *processTransport) error {
	t.platform.mu.Lock()
	job := t.platform.job
	t.platform.job = 0
	t.platform.mu.Unlock()
	if job == 0 {
		return nil
	}
	if err := syscall.CloseHandle(job); err != nil {
		return fmt.Errorf("close job object: %w", err)
	}
	return nil
}

func windowsCallError(operation string, err error) error {
	if err == nil || errors.Is(err, syscall.Errno(0)) {
		err = syscall.EINVAL
	}
	return fmt.Errorf("%s: %w", operation, err)
}
