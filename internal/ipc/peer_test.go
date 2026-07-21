package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"
)

func TestPeerSupportsFullDuplexRPCWithoutReadLoopDeadlock(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	client, err := NewPeer(clientConn, 4)
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewPeer(serverConn, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	defer server.Close()

	if err := client.Handle("inner", func(_ context.Context, request Request) (any, error) {
		var params struct {
			Value int `json:"value"`
		}
		if err := json.Unmarshal(request.Params, &params); err != nil {
			return nil, err
		}
		return map[string]int{"value": params.Value + 1}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := server.Handle("outer", func(ctx context.Context, request Request) (any, error) {
		var inner struct {
			Value int `json:"value"`
		}
		if err := server.Call(ctx, "inner", request.IdempotencyKey+":inner", map[string]int{"value": 41}, &inner); err != nil {
			return nil, err
		}
		return inner, nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := server.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Value int `json:"value"`
	}
	if err := client.Call(ctx, "outer", "event-1", map[string]any{}, &result); err != nil {
		t.Fatalf("Call() error = %v", err)
	}
	if result.Value != 42 {
		t.Fatalf("full-duplex result = %d, want 42", result.Value)
	}
}

func TestPeerUnknownMethodReturnsRPCError(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	client, _ := NewPeer(clientConn, 1)
	server, _ := NewPeer(serverConn, 1)
	defer client.Close()
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = client.Start(ctx)
	_ = server.Start(ctx)
	err := client.Call(ctx, "missing", "request-1", nil, nil)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32601 {
		t.Fatalf("unknown method error = %v", err)
	}
}

func TestPeerNotificationIsDispatched(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	client, _ := NewPeer(clientConn, 1)
	server, _ := NewPeer(serverConn, 1)
	defer client.Close()
	defer server.Close()
	received := make(chan Request, 1)
	if err := server.Handle("worker.ready", func(_ context.Context, request Request) (any, error) {
		received <- request
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = client.Start(ctx)
	_ = server.Start(ctx)
	if err := client.Notify(ctx, "worker.ready", "ready-1", map[string]string{"version": "test"}); err != nil {
		t.Fatal(err)
	}
	select {
	case request := <-received:
		if request.IdempotencyKey != "ready-1" {
			t.Fatalf("notification idempotency key = %q", request.IdempotencyKey)
		}
	case <-ctx.Done():
		t.Fatal("notification was not dispatched")
	}
}
