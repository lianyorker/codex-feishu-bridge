//go:build windows

package store

import (
	"errors"
	"syscall"
	"time"
	"unsafe"
)

const (
	movefileReplaceExisting      = 0x00000001
	movefileWriteThrough         = 0x00000008
	stateReplaceRetries          = 20
	stateReplaceRetryDelay       = 10 * time.Millisecond
	stateReplaceSharingViolation = syscall.Errno(32)
	stateReplaceLockViolation    = syscall.Errno(33)
)

var procMoveFileExW = kernel32.NewProc("MoveFileExW")

func replaceStateFile(source, destination string) error {
	sourcePtr, err := syscall.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	destinationPtr, err := syscall.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		result, _, callErr := procMoveFileExW.Call(
			uintptr(unsafe.Pointer(sourcePtr)),
			uintptr(unsafe.Pointer(destinationPtr)),
			movefileReplaceExisting|movefileWriteThrough,
		)
		if result != 0 {
			return nil
		}
		if attempt >= stateReplaceRetries || !isRetryableStateReplaceError(callErr) {
			return callErr
		}
		time.Sleep(stateReplaceRetryDelay)
	}
}

func isRetryableStateReplaceError(err error) bool {
	return errors.Is(err, syscall.ERROR_ACCESS_DENIED) ||
		errors.Is(err, stateReplaceSharingViolation) ||
		errors.Is(err, stateReplaceLockViolation)
}
