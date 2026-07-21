//go:build !windows

package main

import "testing"

func TestProtectBridgePrivatePathsSkipsHostCodexHome(t *testing.T) {
	if err := protectBridgePrivatePaths("", "", ""); err != nil {
		t.Fatalf("protectBridgePrivatePaths() error = %v", err)
	}
}
