//go:build !windows

package codex

import (
	"io"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	unixTreeHelperMode = "CODEX_UNIX_TREE_HELPER_MODE"
	unixTreePIDFile    = "CODEX_UNIX_TREE_PID_FILE"
)

func TestConfigureProcessCreatesProcessGroup(t *testing.T) {
	cmd := exec.Command("true")
	configureProcess(cmd)
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Fatal("configureProcess() did not enable Setpgid")
	}
	if runtime.GOOS == "linux" {
		field := reflect.ValueOf(cmd.SysProcAttr).Elem().FieldByName("Pdeathsig")
		if !field.IsValid() || field.Int() != int64(syscall.SIGKILL) {
			t.Fatal("configureProcess() did not enable SIGKILL parent-death signal")
		}
	}
}

func TestProcessCloseTerminatesRemainingProcessTree(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := t.TempDir() + "/tree.pids"
	transport, err := startProcess(Options{
		Command: executable,
		Args:    []string{"-test.run=^TestUnixProcessTreeHelper$"},
		Env: []string{
			unixTreeHelperMode + "=parent",
			unixTreePIDFile + "=" + pidFile,
		},
		RemoveEnv: []string{unixTreeHelperMode, unixTreePIDFile},
	})
	if err != nil {
		t.Fatalf("start helper tree: %v", err)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- transport.Wait() }()

	if _, err := transport.Write([]byte("spawn\n")); err != nil {
		t.Fatalf("start helper child: %v", err)
	}
	parentPID, childPID := waitForUnixTreePIDs(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(-parentPID, syscall.SIGKILL) })
	if err := transport.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("Wait() error = %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("Wait() did not return after closing the process tree")
	}
	if !waitForUnixProcessExit(childPID, 5*time.Second) {
		t.Fatalf("child process %d survived Close()", childPID)
	}
}

func TestUnixProcessTreeHelper(t *testing.T) {
	mode := os.Getenv(unixTreeHelperMode)
	if mode == "" {
		return
	}
	if mode == "child" {
		for {
			time.Sleep(time.Second)
		}
	}
	if mode != "parent" {
		os.Exit(2)
	}
	buffer := make([]byte, 1)
	if _, err := os.Stdin.Read(buffer); err != nil {
		os.Exit(2)
	}
	executable, err := os.Executable()
	if err != nil {
		os.Exit(2)
	}
	child := exec.Command(executable, "-test.run=^TestUnixProcessTreeHelper$")
	child.Env = processEnvironment(os.Environ(), []string{
		unixTreeHelperMode + "=child",
		unixTreePIDFile + "=" + os.Getenv(unixTreePIDFile),
	}, []string{unixTreeHelperMode, unixTreePIDFile})
	if err := child.Start(); err != nil {
		os.Exit(2)
	}
	pids := strconv.Itoa(os.Getpid()) + " " + strconv.Itoa(child.Process.Pid)
	if err := os.WriteFile(os.Getenv(unixTreePIDFile), []byte(pids), 0600); err != nil {
		os.Exit(2)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func waitForUnixTreePIDs(t *testing.T, pidFile string) (int, int) {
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

func waitForUnixProcessExit(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return syscall.Kill(pid, 0) == syscall.ESRCH
}
