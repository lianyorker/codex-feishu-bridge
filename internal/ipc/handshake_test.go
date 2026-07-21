package ipc

import (
	"context"
	"encoding/binary"
	"net"
	"strings"
	"testing"
	"time"
)

func TestMutualHandshake(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	secret := []byte(strings.Repeat("s", 32))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	serverErr := make(chan error, 1)
	go func() {
		serverErr <- AuthenticateServer(ctx, serverConn, secret, RoleWorker, RoleGateway)
	}()
	if err := AuthenticateClient(ctx, clientConn, secret, RoleGateway, RoleWorker); err != nil {
		t.Fatalf("AuthenticateClient() error = %v", err)
	}
	if err := <-serverErr; err != nil {
		t.Fatalf("AuthenticateServer() error = %v", err)
	}
}

func TestHandshakeRejectsWrongSecret(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	serverErr := make(chan error, 1)
	go func() {
		err := AuthenticateServer(ctx, serverConn, []byte(strings.Repeat("a", 32)), RoleWorker, RoleGateway)
		_ = serverConn.Close()
		serverErr <- err
	}()
	clientErr := AuthenticateClient(ctx, clientConn, []byte(strings.Repeat("b", 32)), RoleGateway, RoleWorker)
	if clientErr == nil {
		t.Fatal("AuthenticateClient() accepted a mismatched secret")
	}
	if err := <-serverErr; err == nil || !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("AuthenticateServer() error = %v", err)
	}
}

func TestHandshakeRequiresStrongSecret(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	if err := AuthenticateClient(context.Background(), clientConn, []byte("short"), RoleGateway, RoleWorker); err == nil {
		t.Fatal("short IPC secret was accepted")
	}
}

func TestHandshakeFrameRejectsTrailingInvalidJSON(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	payload := []byte(`{"type":"client-hello","role":"gateway","clientNonce":"nonce","mac":"00"} trailing`)
	go func() {
		var header [4]byte
		binary.BigEndian.PutUint32(header[:], uint32(len(payload)))
		_ = writeAll(clientConn, header[:])
		_ = writeAll(clientConn, payload)
	}()
	if _, err := readHandshakeFrame(serverConn); err == nil || !strings.Contains(err.Error(), "trailing IPC handshake data") {
		t.Fatalf("readHandshakeFrame() error = %v", err)
	}
}
