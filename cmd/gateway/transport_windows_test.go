//go:build windows

package main

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/ipc"
)

func newGatewayTestListener(t *testing.T) (net.Listener, string) {
	t.Helper()
	endpoint := fmt.Sprintf(`\\.\pipe\codex-feishu-gateway-test-%d`, time.Now().UnixNano())
	listener, err := ipc.Listen(ipc.ListenConfig{Endpoint: endpoint, SecurityDescriptor: "D:P(A;;GA;;;WD)"})
	if err != nil {
		t.Fatal(err)
	}
	return listener, endpoint
}
