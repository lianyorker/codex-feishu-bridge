//go:build !windows

package main

import (
	"net"
	"path/filepath"
	"testing"

	"github.com/lianyorker/codex-feishu-bridge/internal/ipc"
)

func newGatewayTestListener(t *testing.T) (net.Listener, string) {
	t.Helper()
	endpoint := filepath.Join(t.TempDir(), "worker.sock")
	listener, err := ipc.Listen(ipc.ListenConfig{Endpoint: endpoint, SocketMode: 0o660})
	if err != nil {
		t.Fatal(err)
	}
	return listener, endpoint
}
