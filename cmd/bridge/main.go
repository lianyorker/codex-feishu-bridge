package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/bridge"
	workeripc "github.com/lianyorker/codex-feishu-bridge/internal/bridgeipc/worker"
	"github.com/lianyorker/codex-feishu-bridge/internal/codex"
	"github.com/lianyorker/codex-feishu-bridge/internal/config"
	"github.com/lianyorker/codex-feishu-bridge/internal/ipc"
	"github.com/lianyorker/codex-feishu-bridge/internal/runtimeenv"
	"github.com/lianyorker/codex-feishu-bridge/internal/store"
	"github.com/lianyorker/codex-feishu-bridge/internal/winservice"
)

var version = "dev"

func main() {
	handled, err := winservice.Run("CodexFeishuWorker", func(ctx context.Context) error { return run(ctx) })
	if err == nil && !handled {
		err = run(nil)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(parent context.Context) error {
	configPath := flag.String("config", "worker.json", "path to worker configuration")
	ipcEndpoint := flag.String("ipc", ipc.DefaultEndpoint(), "worker IPC endpoint")
	pipeSDDL := flag.String("pipe-sddl", strings.TrimSpace(os.Getenv("CFB_PIPE_SDDL")), "Windows named pipe security descriptor")
	verbose := flag.Bool("verbose", false, "enable debug logs")
	doctor := flag.Bool("doctor", false, "validate worker configuration, IPC listener, and Codex startup, then exit")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Fprintf(os.Stdout, "codex-feishu-worker %s\n", version)
		return nil
	}

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)

	ipcSecret, err := runtimeenv.WorkerIPCSecret()
	if err != nil {
		return err
	}
	cfg, err := config.LoadWorker(*configPath)
	if err != nil {
		return err
	}
	privateHome := privateCodexHome(cfg)
	if err := prepareBridgePrivateDirectories(cfg.DataDir, privateHome); err != nil {
		return err
	}
	if err := protectBridgePrivatePaths(*configPath, cfg.DataDir, privateHome); err != nil {
		return err
	}

	listener, err := ipc.Listen(ipc.ListenConfig{
		Endpoint:           *ipcEndpoint,
		SecurityDescriptor: *pipeSDDL,
		SocketMode:         0o660,
	})
	if err != nil {
		return fmt.Errorf("listen for gateway IPC: %w", err)
	}
	defer listener.Close()

	state, err := store.Open(cfg.DataDir, store.Options{})
	if err != nil {
		return err
	}
	defer func() {
		if err := state.Close(); err != nil {
			logger.Warn("close state store", "error", err.Error())
		}
	}()
	if err := bridge.CleanupTemporaryImages(cfg.DataDir); err != nil {
		return fmt.Errorf("clean stale temporary images: %w", err)
	}

	ctx := parent
	var cancel context.CancelFunc
	if ctx == nil {
		ctx, cancel = signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	startCtx, startCancel := context.WithTimeout(ctx, 15*time.Second)
	client, initResult, err := codex.Start(startCtx, appServerOptions(cfg, logger, ipcSecret))
	startCancel()
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		if err := client.Close(shutdownCtx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Warn("close codex app-server", "error", err.Error())
		}
	}()
	if !samePath(initResult.CodexHome, cfg.Codex.Home) {
		return fmt.Errorf("codex app-server used unexpected CODEX_HOME %q; want %q", initResult.CodexHome, cfg.Codex.Home)
	}
	if *doctor {
		return writeDoctorStatus(os.Stdout, cfg, initResult.PlatformOS, initResult.CodexHome, *ipcEndpoint)
	}

	messenger := &workeripc.RemoteMessenger{}
	service, err := bridge.NewService(ctx, cfg, state, client, messenger, logger.With("component", "bridge"))
	if err != nil {
		return err
	}
	handlers, err := workeripc.NewHandlers(service, logger.With("component", "worker-ipc"))
	if err != nil {
		return err
	}

	logger.Info("codex feishu worker starting",
		"version", version,
		"codex_platform", initResult.PlatformOS,
		"codex_home", initResult.CodexHome,
		"codex_config", cfg.Codex.Mode,
		"reasoning_effort", cfg.Codex.ReasoningEffort,
		"workspace_count", len(cfg.Workspaces),
		"state_path", state.Path(),
		"ipc", *ipcEndpoint,
	)
	return serveWorker(ctx, listener, ipcSecret, service, messenger, handlers, logger)
}

func writeDoctorStatus(output io.Writer, cfg config.Config, platform, codexHome, ipcEndpoint string) error {
	_, err := fmt.Fprintf(output,
		"OK role=worker version=%s codex_platform=%s codex_config=%s approval_policy=%s approvals_reviewer=%s codex_home=%s ipc=%s\n",
		version, platform, cfg.Codex.Mode, cfg.Codex.ApprovalPolicy, cfg.Codex.ApprovalsReviewer, codexHome, ipcEndpoint,
	)
	return err
}

func serveWorker(
	ctx context.Context,
	listener net.Listener,
	secret []byte,
	service workerRuntime,
	messenger *workeripc.RemoteMessenger,
	handlers *workeripc.Handlers,
	logger *slog.Logger,
) error {
	if listener == nil || service == nil || messenger == nil || handlers == nil {
		return errors.New("worker listener and services are required")
	}
	serviceResult := make(chan error, 1)
	recovered := false
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()

	for {
		conn, err := listener.Accept()
		if err != nil {
			select {
			case serviceErr := <-serviceResult:
				return serviceErr
			default:
			}
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("accept gateway IPC: %w", err)
		}
		authCtx, authCancel := context.WithTimeout(ctx, 12*time.Second)
		err = ipc.AuthenticateServer(authCtx, conn, secret, ipc.RoleWorker, ipc.RoleGateway)
		authCancel()
		if err != nil {
			_ = conn.Close()
			logger.Warn("reject gateway IPC connection", "error", err.Error())
			continue
		}
		peer, err := ipc.NewPeer(conn, 32)
		if err != nil {
			_ = conn.Close()
			return err
		}
		handlers.SetReady(false)
		if err := handlers.Register(peer); err != nil {
			_ = peer.Close()
			return err
		}
		if err := peer.Start(ctx); err != nil {
			_ = peer.Close()
			return err
		}
		if err := messenger.Bind(peer); err != nil {
			_ = peer.Close()
			return err
		}

		if !recovered {
			if err := service.Recover(ctx); err != nil {
				messenger.Unbind(peer)
				_ = peer.Close()
				return fmt.Errorf("recover worker state: %w", err)
			}
			recovered = true
			go func() {
				err := service.Run(ctx)
				serviceResult <- err
				_ = listener.Close()
			}()
		} else {
			syncCtx, syncCancel := context.WithTimeout(ctx, 15*time.Second)
			if err := service.SyncCards(syncCtx); err != nil {
				logger.Warn("sync cards after gateway reconnect", "error", err.Error())
			}
			syncCancel()
		}
		handlers.SetReady(true)
		if err := workeripc.NotifyReady(ctx, peer, version); err != nil {
			handlers.SetReady(false)
			messenger.Unbind(peer)
			_ = peer.Close()
			logger.Warn("notify gateway that worker is ready", "error", err.Error())
			continue
		}
		logger.Info("gateway IPC connected")

		select {
		case <-ctx.Done():
			handlers.SetReady(false)
			messenger.Unbind(peer)
			_ = peer.Close()
			return nil
		case serviceErr := <-serviceResult:
			handlers.SetReady(false)
			messenger.Unbind(peer)
			_ = peer.Close()
			return serviceErr
		case <-peer.Done():
			handlers.SetReady(false)
			messenger.Unbind(peer)
			logger.Warn("gateway IPC disconnected", "error", peer.Err())
			_ = peer.Close()
		}
	}
}

type workerRuntime interface {
	Recover(context.Context) error
	Run(context.Context) error
	SyncCards(context.Context) error
}

func appServerOptions(cfg config.Config, logger *slog.Logger, ipcSecret []byte) codex.Options {
	return codex.Options{
		Command: cfg.Codex.Bin,
		Args:    codex.AppServerArgs(),
		Dir:     cfg.DataDir,
		Env: []string{
			"CODEX_HOME=" + cfg.Codex.Home,
		},
		RemoveEnv: []string{
			"FEISHU_APP_ID",
			"FEISHU_APP_SECRET",
			"CODEX_HOME",
			runtimeenv.IPCSecretName,
		},
		Logger: logger.With("component", "codex"),
		Initialize: codex.InitializeParams{
			ClientInfo: codex.ClientInfo{
				Name:    "codex_feishu_worker",
				Title:   "Codex Feishu Worker",
				Version: version,
			},
			Capabilities: &codex.Capabilities{ExperimentalAPI: true},
		},
		SensitiveValues: []string{
			string(ipcSecret),
			strings.TrimSpace(os.Getenv("OPENAI_API_KEY")),
			strings.TrimSpace(os.Getenv("CODEX_ACCESS_TOKEN")),
		},
	}
}

func privateCodexHome(cfg config.Config) string {
	if cfg.Codex.Mode == config.CodexModeHost {
		return ""
	}
	return cfg.Codex.Home
}

func samePath(left, right string) bool {
	resolve := func(path string) string {
		path, err := filepath.Abs(path)
		if err != nil {
			return ""
		}
		path = filepath.Clean(path)
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			path = filepath.Clean(resolved)
		}
		return path
	}
	left, right = resolve(left), resolve(right)
	if left == "" || right == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(left, right)
	}
	return left == right
}
