//go:build !windows

package store

import "os"

func replaceStateFile(source, destination string) error {
	return os.Rename(source, destination)
}
