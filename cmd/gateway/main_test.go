package main

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/bridgeipc"
	workeripc "github.com/lianyorker/codex-feishu-bridge/internal/bridgeipc/worker"
	"github.com/lianyorker/codex-feishu-bridge/internal/ipc"
	"github.com/lianyorker/codex-feishu-bridge/internal/runtimeenv"
)

func TestNextRetryDelayIsBounded(t *testing.T) {
	tests := []struct {
		current time.Duration
		want    time.Duration
	}{
		{0, time.Second},
		{time.Second, 2 * time.Second},
		{16 * time.Second, 30 * time.Second},
		{30 * time.Second, 30 * time.Second},
		{time.Minute, 30 * time.Second},
	}
	for _, test := range tests {
		if got := nextRetryDelay(test.current); got != test.want {
			t.Fatalf("nextRetryDelay(%s) = %s, want %s", test.current, got, test.want)
		}
	}
}

func TestEstablishedSessionResetsRetryDelay(t *testing.T) {
	if got := sessionRetryDelay(30*time.Second, bridgeipc.ReadyInfo{WorkerVersion: "0.4.0"}); got != time.Second {
		t.Fatalf("sessionRetryDelay(established) = %s, want 1s", got)
	}
	if got := sessionRetryDelay(8*time.Second, bridgeipc.ReadyInfo{}); got != 8*time.Second {
		t.Fatalf("sessionRetryDelay(not ready) = %s, want 8s", got)
	}
}

func TestGatewayDoctorWaitsForAuthenticatedWorkerReady(t *testing.T) {
	listener, endpoint := newGatewayTestListener(t)
	defer listener.Close()
	secret := []byte(strings.Repeat("s", 32))
	serverErr := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := ipc.AuthenticateServer(ctx, conn, secret, ipc.RoleWorker, ipc.RoleGateway); err != nil {
			serverErr <- err
			return
		}
		peer, err := ipc.NewPeer(conn, 4)
		if err != nil {
			serverErr <- err
			return
		}
		defer peer.Close()
		if err := peer.Start(ctx); err != nil {
			serverErr <- err
			return
		}
		if err := workeripc.NotifyReady(ctx, peer, "0.4.0"); err != nil {
			serverErr <- err
			return
		}
		<-peer.Done()
		serverErr <- nil
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	info, err := runGatewaySession(ctx, endpoint, runtimeenv.GatewayEnvironment{
		AppID: "cli_test", AppSecret: "secret", IPCSecret: secret,
	}, true, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("runGatewaySession(doctor) error = %v", err)
	}
	if info.ProtocolVersion != bridgeipc.ProtocolVersion || info.WorkerVersion != "0.4.0" {
		t.Fatalf("worker ready info = %+v", info)
	}
	cancel()
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}
