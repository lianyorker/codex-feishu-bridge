//go:build !windows

package ipc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
)

func DefaultEndpoint() string { return "/run/codex-feishu-bridge/worker.sock" }

func listen(config ListenConfig) (net.Listener, error) {
	endpoint := strings.TrimSpace(config.Endpoint)
	if !filepath.IsAbs(endpoint) {
		return nil, errors.New("Unix IPC endpoint must be an absolute path")
	}
	parent := filepath.Dir(endpoint)
	info, err := os.Lstat(parent)
	if err != nil {
		return nil, fmt.Errorf("inspect IPC socket directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("IPC socket parent must be a real directory")
	}
	if existing, err := os.Lstat(endpoint); err == nil {
		if existing.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("IPC endpoint exists and is not a socket")
		}
		probe, dialErr := net.Dial("unix", endpoint)
		if dialErr == nil {
			_ = probe.Close()
			return nil, errors.New("IPC endpoint is already active")
		}
		if err := os.Remove(endpoint); err != nil {
			return nil, fmt.Errorf("remove stale IPC socket: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("inspect IPC endpoint: %w", err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: endpoint, Net: "unix"})
	if err != nil {
		return nil, err
	}
	listener.SetUnlinkOnClose(true)
	mode := config.SocketMode
	if mode == 0 {
		mode = 0o660
	}
	if mode.Perm()&0o007 != 0 {
		_ = listener.Close()
		return nil, errors.New("IPC socket mode must not grant access to other users")
	}
	if err := os.Chmod(endpoint, mode.Perm()); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("set IPC socket permissions: %w", err)
	}
	return listener, nil
}

func dial(ctx context.Context, endpoint string) (net.Conn, error) {
	endpoint = strings.TrimSpace(endpoint)
	if !filepath.IsAbs(endpoint) {
		return nil, errors.New("Unix IPC endpoint must be an absolute path")
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", endpoint)
}
