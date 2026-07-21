//go:build !windows

package codex

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	processTerminationGracePeriod        = 2 * time.Second
	processTerminationConfirmationPeriod = 2 * time.Second
)

type platformProcessState struct{}

func configureProcess(cmd *exec.Cmd) {
	attributes := &syscall.SysProcAttr{Setpgid: true}
	configureParentDeathSignal(attributes)
	cmd.SysProcAttr = attributes
}

func attachProcess(_ *processTransport) error { return nil }

func terminateProcess(t *processTransport) error {
	if t.cmd.Process == nil {
		return nil
	}
	pid := t.cmd.Process.Pid
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if killErr := t.cmd.Process.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			return errors.Join(
				fmt.Errorf("terminate process group: %w", err),
				fmt.Errorf("kill app-server process: %w", killErr),
			)
		}
		return fmt.Errorf("terminate process group: %w", err)
	}
	if waitForProcessGroupExit(pid, processTerminationGracePeriod) {
		return nil
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("kill process group: %w", err)
	}
	if !waitForProcessGroupExit(pid, processTerminationConfirmationPeriod) {
		return fmt.Errorf("process group %d still exists after SIGKILL", pid)
	}
	return nil
}

func releaseProcess(_ *processTransport) error { return nil }

func waitForProcessGroupExit(pid int, timeout time.Duration) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := syscall.Kill(-pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			return false
		}
	}
}
