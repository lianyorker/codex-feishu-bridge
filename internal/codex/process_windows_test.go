//go:build windows

package codex

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	windowsTreeHelperMode = "CODEX_WINDOWS_TREE_HELPER_MODE"
	windowsTreePIDFile    = "CODEX_WINDOWS_TREE_PID_FILE"
	processSynchronize    = 0x00100000
	waitObject0           = 0
	waitTimeout           = 258
)

func TestWindowsProcessKillTerminatesProcessTree(t *testing.T) {
	transport, pidFile := startWindowsTreeHelper(t)
	waitDone := make(chan error, 1)
	go func() { waitDone <- transport.Wait() }()

	if _, err := transport.Write([]byte("spawn\n")); err != nil {
		t.Fatalf("start helper child: %v", err)
	}
	parentPID, childPID := waitForWindowsTreePIDs(t, pidFile)
	t.Cleanup(func() {
		terminateWindowsPID(childPID)
		terminateWindowsPID(parentPID)
	})

	if err := transport.Kill(); err != nil {
		t.Fatalf("Kill() error = %v", err)
	}
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait() did not return after terminating the job")
	}
	if err := waitForWindowsProcessExit(childPID, 5*time.Second); err != nil {
		t.Fatalf("child process survived Kill(): %v", err)
	}
}

func TestWindowsJobObjectKillsProcessTreeWhenOwnerExits(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := t.TempDir() + `\tree.pids`
	owner := exec.Command(executable, "-test.run=^TestWindowsProcessTreeHelper$")
	owner.Env = processEnvironment(os.Environ(), []string{
		windowsTreeHelperMode + "=owner",
		windowsTreePIDFile + "=" + pidFile,
	}, []string{windowsTreeHelperMode, windowsTreePIDFile})
	output, err := owner.CombinedOutput()
	if err != nil {
		t.Fatalf("owner helper failed: %v; output=%s", err, output)
	}
	parentPID, childPID := waitForWindowsTreePIDs(t, pidFile)
	t.Cleanup(func() {
		terminateWindowsPID(childPID)
		terminateWindowsPID(parentPID)
	})
	if err := waitForWindowsProcessExit(childPID, 5*time.Second); err != nil {
		t.Fatalf("child process survived owner exit: %v", err)
	}
}

func TestWindowsProcessTreeHelper(t *testing.T) {
	mode := os.Getenv(windowsTreeHelperMode)
	if mode == "" {
		return
	}
	pidFile := os.Getenv(windowsTreePIDFile)
	switch mode {
	case "owner":
		executable, err := os.Executable()
		if err != nil {
			helperExit(err)
		}
		transport, err := startProcess(Options{
			Command: executable,
			Args:    []string{"-test.run=^TestWindowsProcessTreeHelper$"},
			Env: []string{
				windowsTreeHelperMode + "=parent",
				windowsTreePIDFile + "=" + pidFile,
			},
			RemoveEnv: []string{windowsTreeHelperMode, windowsTreePIDFile},
		})
		if err != nil {
			helperExit(err)
		}
		if _, err := transport.Write([]byte("spawn\n")); err != nil {
			helperExit(err)
		}
		waitForWindowsTreePIDs(t, pidFile)
		os.Exit(0)
	case "parent":
		if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
			helperExit(err)
		}
		executable, err := os.Executable()
		if err != nil {
			helperExit(err)
		}
		child := exec.Command(executable, "-test.run=^TestWindowsProcessTreeHelper$")
		child.Env = processEnvironment(os.Environ(), []string{
			windowsTreeHelperMode + "=child",
			windowsTreePIDFile + "=" + pidFile,
		}, []string{windowsTreeHelperMode, windowsTreePIDFile})
		if err := child.Start(); err != nil {
			helperExit(err)
		}
		pids := fmt.Sprintf("%d %d", os.Getpid(), child.Process.Pid)
		if err := os.WriteFile(pidFile, []byte(pids), 0600); err != nil {
			helperExit(err)
		}
		_ = child.Wait()
		os.Exit(0)
	case "child":
		for {
			time.Sleep(time.Second)
		}
	default:
		helperExit(fmt.Errorf("unknown helper mode %q", mode))
	}
}

func startWindowsTreeHelper(t *testing.T) (*processTransport, string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := t.TempDir() + `\tree.pids`
	transport, err := startProcess(Options{
		Command: executable,
		Args:    []string{"-test.run=^TestWindowsProcessTreeHelper$"},
		Env: []string{
			windowsTreeHelperMode + "=parent",
			windowsTreePIDFile + "=" + pidFile,
		},
		RemoveEnv: []string{windowsTreeHelperMode, windowsTreePIDFile},
	})
	if err != nil {
		t.Fatalf("start helper tree: %v", err)
	}
	t.Cleanup(func() {
		_ = transport.Kill()
	})
	return transport, pidFile
}

func waitForWindowsTreePIDs(t *testing.T, pidFile string) (int, int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(pidFile)
		if err == nil {
			fields := strings.Fields(string(data))
			if len(fields) == 2 {
				parentPID, parentErr := strconv.Atoi(fields[0])
				childPID, childErr := strconv.Atoi(fields[1])
				if parentErr == nil && childErr == nil {
					return parentPID, childPID
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("helper process tree did not write %s", pidFile)
	return 0, 0
}

func waitForWindowsProcessExit(pid int, timeout time.Duration) error {
	process, err := syscall.OpenProcess(processSynchronize, false, uint32(pid))
	if err != nil {
		if errors.Is(err, syscall.Errno(87)) {
			return nil
		}
		return fmt.Errorf("open process %d: %w", pid, err)
	}
	defer syscall.CloseHandle(process)
	result, err := syscall.WaitForSingleObject(process, uint32(timeout/time.Millisecond))
	if err != nil {
		return fmt.Errorf("wait for process %d: %w", pid, err)
	}
	if result == waitObject0 {
		return nil
	}
	if result == waitTimeout {
		return fmt.Errorf("process %d did not exit within %s", pid, timeout)
	}
	return fmt.Errorf("wait for process %d returned status %d", pid, result)
}

func terminateWindowsPID(pid int) {
	process, err := syscall.OpenProcess(processTerminate, false, uint32(pid))
	if err != nil {
		return
	}
	_ = syscall.TerminateProcess(process, 1)
	_ = syscall.CloseHandle(process)
}

func helperExit(err error) {
	_, _ = fmt.Fprintln(os.Stderr, err)
	os.Exit(2)
}
