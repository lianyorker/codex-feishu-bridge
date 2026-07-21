//go:build windows

package ipc

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"
)

func TestWindowsNamedPipeTransport(t *testing.T) {
	endpoint := fmt.Sprintf(`\\.\pipe\codex-feishu-bridge-test-%d`, time.Now().UnixNano())
	listener, err := Listen(ListenConfig{
		Endpoint:           endpoint,
		SecurityDescriptor: "D:P(A;;GA;;;WD)",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	serverConn := make(chan io.ReadWriteCloser, 1)
	serverErr := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		serverConn <- conn
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, err := Dial(ctx, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	select {
	case server := <-serverConn:
		defer server.Close()
		go func() { _, _ = client.Write([]byte("ok")) }()
		buffer := make([]byte, 2)
		if _, err := io.ReadFull(server, buffer); err != nil || string(buffer) != "ok" {
			t.Fatalf("named pipe read = %q, %v", buffer, err)
		}
	case err := <-serverErr:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestWindowsNamedPipeRequiresExplicitSDDL(t *testing.T) {
	if _, err := Listen(ListenConfig{Endpoint: DefaultEndpoint()}); err == nil {
		t.Fatal("named pipe listener accepted an empty SDDL")
	}
}
