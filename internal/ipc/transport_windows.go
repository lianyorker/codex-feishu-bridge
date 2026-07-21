//go:build windows

package ipc

import (
	"context"
	"errors"
	"net"
	"strings"

	"github.com/Microsoft/go-winio"
)

func DefaultEndpoint() string { return `\\.\pipe\codex-feishu-bridge-worker` }

func listen(config ListenConfig) (net.Listener, error) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(config.Endpoint)), `\\.\pipe\`) {
		return nil, errors.New("Windows IPC endpoint must use the \\\\.\\pipe\\ prefix")
	}
	if strings.TrimSpace(config.SecurityDescriptor) == "" {
		return nil, errors.New("Windows IPC pipe SDDL is required")
	}
	return winio.ListenPipe(config.Endpoint, &winio.PipeConfig{
		SecurityDescriptor: config.SecurityDescriptor,
		InputBufferSize:    64 << 10,
		OutputBufferSize:   64 << 10,
	})
}

func dial(ctx context.Context, endpoint string) (net.Conn, error) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(endpoint)), `\\.\pipe\`) {
		return nil, errors.New("Windows IPC endpoint must use the \\\\.\\pipe\\ prefix")
	}
	return winio.DialPipeContext(ctx, endpoint)
}
