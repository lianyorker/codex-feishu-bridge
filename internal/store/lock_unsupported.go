//go:build !windows && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package store

import (
	"fmt"
	"runtime"
)

func acquireProcessLock(path string) (processLock, error) {
	return nil, fmt.Errorf("process-level store locking is unsupported on %s: %s", runtime.GOOS, path)
}
