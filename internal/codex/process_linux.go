//go:build linux

package codex

import "syscall"

func configureParentDeathSignal(attributes *syscall.SysProcAttr) {
	attributes.Pdeathsig = syscall.SIGKILL
}
