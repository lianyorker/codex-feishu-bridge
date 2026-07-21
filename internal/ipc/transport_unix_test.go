//go:build !windows

package ipc

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUnixSocketTransport(t *testing.T) {
	endpoint := filepath.Join(t.TempDir(), "worker.sock")
	listener, err := Listen(ListenConfig{Endpoint: endpoint, SocketMode: 0o660})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	info, err := os.Stat(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o660 {
		t.Fatalf("socket mode = %o, want 660", info.Mode().Perm())
	}
	accepted := make(chan io.ReadWriteCloser, 1)
	go func() {
		conn, _ := listener.Accept()
		accepted <- conn
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	client, err := Dial(ctx, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server := <-accepted
	defer server.Close()
	go func() { _, _ = client.Write([]byte("ok")) }()
	buffer := make([]byte, 2)
	if _, err := io.ReadFull(server, buffer); err != nil || string(buffer) != "ok" {
		t.Fatalf("Unix socket read = %q, %v", buffer, err)
	}
}
