package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/bridgeipc"
	gatewayipc "github.com/lianyorker/codex-feishu-bridge/internal/bridgeipc/gateway"
	"github.com/lianyorker/codex-feishu-bridge/internal/feishu"
	"github.com/lianyorker/codex-feishu-bridge/internal/ipc"
	"github.com/lianyorker/codex-feishu-bridge/internal/runtimeenv"
	"github.com/lianyorker/codex-feishu-bridge/internal/winservice"
)

var version = "dev"

func main() {
	handled, err := winservice.Run("CodexFeishuGateway", func(ctx context.Context) error { return run(ctx) })
	if err == nil && !handled {
		err = run(nil)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(parent context.Context) error {
	ipcEndpoint := flag.String("ipc", ipc.DefaultEndpoint(), "worker IPC endpoint")
	verbose := flag.Bool("verbose", false, "enable debug logs")
	doctor := flag.Bool("doctor", false, "validate credentials and worker IPC readiness, then exit")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Fprintf(os.Stdout, "codex-feishu-gateway %s\n", version)
		return nil
	}

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)
	environment, err := runtimeenv.Gateway()
	if err != nil {
		return err
	}
	ctx := parent
	var cancel context.CancelFunc
	if ctx == nil {
		ctx, cancel = signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()

	if *doctor {
		info, err := runGatewaySession(ctx, *ipcEndpoint, environment, true, logger)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stdout, "OK role=gateway version=%s worker_version=%s ipc_protocol=%d ipc=%s\n",
			version, info.WorkerVersion, info.ProtocolVersion, *ipcEndpoint)
		return nil
	}

	delay := time.Second
	for {
		info, err := runGatewaySession(ctx, *ipcEndpoint, environment, false, logger)
		if ctx.Err() != nil {
			return nil
		}
		delay = sessionRetryDelay(delay, info)
		logger.Warn("gateway session ended; reconnecting", "error", err, "retry_in", delay)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		delay = nextRetryDelay(delay)
	}
}

func sessionRetryDelay(current time.Duration, info bridgeipc.ReadyInfo) time.Duration {
	if strings.TrimSpace(info.WorkerVersion) != "" {
		return time.Second
	}
	return current
}

func runGatewaySession(
	ctx context.Context,
	endpoint string,
	environment runtimeenv.GatewayEnvironment,
	doctor bool,
	logger *slog.Logger,
) (bridgeipc.ReadyInfo, error) {
	dialCtx, dialCancel := context.WithTimeout(ctx, 10*time.Second)
	conn, err := ipc.Dial(dialCtx, endpoint)
	dialCancel()
	if err != nil {
		return bridgeipc.ReadyInfo{}, fmt.Errorf("connect to worker IPC: %w", err)
	}
	defer conn.Close()
	authCtx, authCancel := context.WithTimeout(ctx, 12*time.Second)
	err = ipc.AuthenticateClient(authCtx, conn, environment.IPCSecret, ipc.RoleGateway, ipc.RoleWorker)
	authCancel()
	if err != nil {
		return bridgeipc.ReadyInfo{}, fmt.Errorf("authenticate worker IPC: %w", err)
	}
	peer, err := ipc.NewPeer(conn, 32)
	if err != nil {
		return bridgeipc.ReadyInfo{}, err
	}
	defer peer.Close()
	remoteHandler, err := gatewayipc.NewRemoteHandler(peer)
	if err != nil {
		return bridgeipc.ReadyInfo{}, err
	}
	gateway, err := feishu.NewGateway(environment.AppID, environment.AppSecret, remoteHandler, logger)
	if err != nil {
		return bridgeipc.ReadyInfo{}, err
	}
	if err := gatewayipc.RegisterHandlers(peer, gateway); err != nil {
		return bridgeipc.ReadyInfo{}, err
	}
	ready, err := gatewayipc.RegisterReadyHandler(peer)
	if err != nil {
		return bridgeipc.ReadyInfo{}, err
	}
	sessionCtx, sessionCancel := context.WithCancel(ctx)
	defer sessionCancel()
	if err := peer.Start(sessionCtx); err != nil {
		return bridgeipc.ReadyInfo{}, err
	}

	var info bridgeipc.ReadyInfo
	select {
	case info = <-ready:
		logger.Info("worker IPC ready", "worker_version", info.WorkerVersion, "ipc_protocol", info.ProtocolVersion)
	case <-peer.Done():
		return bridgeipc.ReadyInfo{}, fmt.Errorf("worker IPC closed before ready: %w", peer.Err())
	case <-ctx.Done():
		return bridgeipc.ReadyInfo{}, ctx.Err()
	}
	if doctor {
		return info, nil
	}

	gatewayResult := make(chan error, 1)
	go func() { gatewayResult <- gateway.Run(sessionCtx) }()
	var sessionErr error
	gatewayStopped := false
	select {
	case <-ctx.Done():
		sessionErr = nil
	case <-peer.Done():
		sessionErr = fmt.Errorf("worker IPC disconnected: %w", peer.Err())
	case err := <-gatewayResult:
		gatewayStopped = true
		if err == nil {
			sessionErr = errors.New("Feishu gateway stopped")
		} else {
			sessionErr = err
		}
	}
	sessionCancel()
	_ = peer.Close()
	if !gatewayStopped {
		select {
		case <-gatewayResult:
		case <-time.After(5 * time.Second):
		}
	}
	return info, sessionErr
}

func nextRetryDelay(current time.Duration) time.Duration {
	if current < time.Second {
		return time.Second
	}
	if current >= 30*time.Second {
		return 30 * time.Second
	}
	next := current * 2
	if next > 30*time.Second {
		return 30 * time.Second
	}
	return next
}
