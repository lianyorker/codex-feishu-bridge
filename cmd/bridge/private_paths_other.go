//go:build !windows

package main

import (
	"fmt"
	"os"
)

func protectBridgePrivatePaths(_, _, codexHome string) error {
	if codexHome == "" {
		return nil
	}
	if err := os.Chmod(codexHome, 0o700); err != nil {
		return fmt.Errorf("protect isolated CODEX_HOME: %w", err)
	}
	return nil
}
