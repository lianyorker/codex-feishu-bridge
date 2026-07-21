//go:build !windows && !linux

package codex

import "syscall"

func configureParentDeathSignal(_ *syscall.SysProcAttr) {}
