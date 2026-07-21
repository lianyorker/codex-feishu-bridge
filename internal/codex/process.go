package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Start launches `codex.cmd app-server --stdio`, completes the initialize
// handshake, and returns a ready client. Arguments are passed directly to
// os/exec; no shell command string is constructed.
func Start(ctx context.Context, options Options) (*Client, InitializeResult, error) {
	options = withDefaults(options)
	transport, err := startProcess(options)
	if err != nil {
		return nil, InitializeResult{}, err
	}
	client := NewClient(transport, options)
	result, err := client.Initialize(ctx, options.Initialize)
	if err != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = client.Close(closeCtx)
		return nil, InitializeResult{}, fmt.Errorf("initialize codex app-server: %w", err)
	}
	return client, result, nil
}

type processTransport struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser

	waitOnce sync.Once
	waitDone chan struct{}
	waitErr  error

	killOnce sync.Once
	killErr  error
	platform platformProcessState
}

func startProcess(options Options) (*processTransport, error) {
	cmd := exec.Command(options.Command, options.Args...)
	cmd.Dir = options.Dir
	configureProcess(cmd)
	if options.Env != nil || len(options.RemoveEnv) > 0 {
		cmd.Env = processEnvironment(os.Environ(), options.Env, options.RemoveEnv)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open codex app-server stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("open codex app-server stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("open codex app-server stderr: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, fmt.Errorf("start %s: %w", options.Command, err)
	}
	transport := &processTransport{
		cmd:      cmd,
		stdin:    stdin,
		stdout:   stdout,
		stderr:   stderr,
		waitDone: make(chan struct{}),
	}
	if err := attachProcess(transport); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, fmt.Errorf("contain %s process tree: %w", options.Command, err)
	}
	return transport, nil
}

func processEnvironment(base, additions, removed []string) []string {
	result := make([]string, 0, len(base)+len(additions))
	overridden := make([]string, 0, len(removed)+len(additions))
	overridden = append(overridden, removed...)
	for _, entry := range additions {
		name, _, found := strings.Cut(entry, "=")
		if found {
			overridden = append(overridden, name)
		}
	}
	for _, entry := range base {
		name, _, found := strings.Cut(entry, "=")
		if found && envNameRemoved(name, overridden) {
			continue
		}
		result = append(result, entry)
	}
	return append(result, additions...)
}

func envNameRemoved(name string, removed []string) bool {
	for _, candidate := range removed {
		if name == candidate || (runtime.GOOS == "windows" && strings.EqualFold(name, candidate)) {
			return true
		}
	}
	return false
}

func (t *processTransport) Read(p []byte) (int, error)  { return t.stdout.Read(p) }
func (t *processTransport) Write(p []byte) (int, error) { return t.stdin.Write(p) }
func (t *processTransport) Close() error                { return t.stdin.Close() }
func (t *processTransport) StderrReader() io.Reader     { return t.stderr }

func (t *processTransport) Kill() error {
	t.killOnce.Do(func() {
		t.killErr = terminateProcess(t)
	})
	return t.killErr
}

func (t *processTransport) Wait() error {
	t.waitOnce.Do(func() {
		waitErr := t.cmd.Wait()
		killErr := t.Kill()
		releaseErr := releaseProcess(t)
		if killErr != nil {
			killErr = fmt.Errorf("terminate codex process tree: %w", killErr)
		}
		if releaseErr != nil {
			releaseErr = fmt.Errorf("release codex process tree: %w", releaseErr)
		}
		t.waitErr = errors.Join(waitErr, killErr, releaseErr)
		close(t.waitDone)
	})
	<-t.waitDone
	return t.waitErr
}
