package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/bridge"
	gatewayipc "github.com/lianyorker/codex-feishu-bridge/internal/bridgeipc/gateway"
	workeripc "github.com/lianyorker/codex-feishu-bridge/internal/bridgeipc/worker"
	"github.com/lianyorker/codex-feishu-bridge/internal/config"
	"github.com/lianyorker/codex-feishu-bridge/internal/ipc"
	"github.com/lianyorker/codex-feishu-bridge/internal/runtimeenv"
)

func TestAppServerOptionsIsolateCodexAndFeishuEnvironment(t *testing.T) {
	cfg := config.Config{
		Codex: config.CodexConfig{
			Mode: config.CodexModeIsolated,
			Bin:  "codex-test",
			Home: t.TempDir(),
		},
		DataDir: t.TempDir(),
	}
	ipcSecret := []byte(strings.Repeat("s", 32))
	options := appServerOptions(cfg, slog.Default(), ipcSecret)
	if options.Command != cfg.Codex.Bin || options.Dir != cfg.DataDir {
		t.Fatalf("unexpected command options: %+v", options)
	}
	if len(options.Env) != 1 || options.Env[0] != "CODEX_HOME="+cfg.Codex.Home {
		t.Fatalf("isolated environment = %#v", options.Env)
	}
	for _, name := range []string{"FEISHU_APP_ID", "FEISHU_APP_SECRET", "CODEX_HOME", runtimeenv.IPCSecretName} {
		if !slices.Contains(options.RemoveEnv, name) {
			t.Errorf("RemoveEnv does not contain %q", name)
		}
	}
	if options.Initialize.Capabilities == nil || !options.Initialize.Capabilities.ExperimentalAPI {
		t.Fatal("app-server experimental API capability is not enabled for runtime workspace roots")
	}
	if !slices.Contains(options.SensitiveValues, string(ipcSecret)) {
		t.Fatal("IPC secret is not redacted from Codex logs")
	}
}

func TestHostCodexHomeIsInjectedButNotPrivate(t *testing.T) {
	cfg := config.Config{
		Codex: config.CodexConfig{
			Mode: config.CodexModeHost,
			Bin:  "codex-test",
			Home: t.TempDir(),
		},
		DataDir: t.TempDir(),
	}
	options := appServerOptions(cfg, slog.Default(), []byte(strings.Repeat("s", 32)))
	if len(options.Env) != 1 || options.Env[0] != "CODEX_HOME="+cfg.Codex.Home {
		t.Fatalf("host environment = %#v", options.Env)
	}
	if got := privateCodexHome(cfg); got != "" {
		t.Fatalf("privateCodexHome(host) = %q, want empty", got)
	}
	cfg.Codex.Mode = config.CodexModeIsolated
	if got := privateCodexHome(cfg); got != cfg.Codex.Home {
		t.Fatalf("privateCodexHome(isolated) = %q, want %q", got, cfg.Codex.Home)
	}
}

func TestSamePathRejectsEmptyAndAcceptsEquivalentPath(t *testing.T) {
	path := t.TempDir()
	if !samePath(path, path) {
		t.Fatalf("samePath(%q, %q) = false", path, path)
	}
	if samePath("", path) {
		t.Fatal("samePath accepted an empty path")
	}
}

func TestWriteDoctorStatusIncludesApprovalConfiguration(t *testing.T) {
	previousVersion := version
	version = "0.4.2-test"
	t.Cleanup(func() { version = previousVersion })
	cfg := config.Config{Codex: config.CodexConfig{
		Mode:              config.CodexModeHost,
		ApprovalPolicy:    "never",
		ApprovalsReviewer: "auto_review",
	}}
	var output strings.Builder
	if err := writeDoctorStatus(&output, cfg, "windows", `C:\Users\test\.codex`, `\\.\pipe\codex-feishu`); err != nil {
		t.Fatalf("writeDoctorStatus() error = %v", err)
	}
	for _, value := range []string{
		"version=0.4.2-test",
		"codex_config=host",
		"approval_policy=never",
		"approvals_reviewer=auto_review",
	} {
		if !strings.Contains(output.String(), value) {
			t.Errorf("doctor output %q does not contain %q", output.String(), value)
		}
	}
}

func TestServeWorkerRecoversBeforeReadyAndSyncsOnReconnect(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte(strings.Repeat("s", 32))
	runtime := &workerRuntimeStub{}
	messenger := &workeripc.RemoteMessenger{}
	handlers, err := workeripc.NewHandlers(runtime, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveResult := make(chan error, 1)
	go func() {
		serveResult <- serveWorker(ctx, listener, secret, runtime, messenger, handlers, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()

	first := connectTestGateway(t, ctx, listener.Addr().String(), secret)
	if runtime.recoverCount.Load() != 1 || runtime.syncCount.Load() != 0 {
		t.Fatalf("first connection counts = recover %d sync %d", runtime.recoverCount.Load(), runtime.syncCount.Load())
	}
	_ = first.Close()
	second := connectTestGateway(t, ctx, listener.Addr().String(), secret)
	if runtime.recoverCount.Load() != 1 || runtime.syncCount.Load() != 1 {
		t.Fatalf("second connection counts = recover %d sync %d", runtime.recoverCount.Load(), runtime.syncCount.Load())
	}
	_ = second.Close()
	cancel()
	select {
	case err := <-serveResult:
		if err != nil {
			t.Fatalf("serveWorker() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serveWorker() did not stop")
	}
}

func connectTestGateway(t *testing.T, ctx context.Context, address string, secret []byte) *ipc.Peer {
	t.Helper()
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	authCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := ipc.AuthenticateClient(authCtx, conn, secret, ipc.RoleGateway, ipc.RoleWorker); err != nil {
		t.Fatal(err)
	}
	peer, err := ipc.NewPeer(conn, 4)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := gatewayipc.RegisterReadyHandler(peer)
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
		return peer
	case <-time.After(2 * time.Second):
		_ = peer.Close()
		t.Fatal("worker.ready was not received")
		return nil
	}
}

type workerRuntimeStub struct {
	recoverCount atomic.Int32
	syncCount    atomic.Int32
}

func (s *workerRuntimeStub) Recover(context.Context) error {
	s.recoverCount.Add(1)
	return nil
}

func (s *workerRuntimeStub) Run(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

func (s *workerRuntimeStub) SyncCards(context.Context) error {
	s.syncCount.Add(1)
	return nil
}

func (s *workerRuntimeStub) HandleMessage(context.Context, bridge.Message) error { return nil }

func (s *workerRuntimeStub) HandleCardAction(context.Context, bridge.CardAction) (bridge.ActionResult, error) {
	return bridge.ActionResult{Message: "ok"}, nil
}
