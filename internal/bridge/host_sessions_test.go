package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/codex"
	"github.com/lianyorker/codex-feishu-bridge/internal/config"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	"github.com/lianyorker/codex-feishu-bridge/internal/store"
)

type hostCodex struct {
	*fakeCodex

	hostMu   sync.Mutex
	threads  []codex.Thread
	reads    map[string]codex.Thread
	lastFork codex.ThreadForkParams
	released []string
}

func newHostCodex(threads ...codex.Thread) *hostCodex {
	reads := make(map[string]codex.Thread, len(threads))
	for _, thread := range threads {
		reads[thread.ID] = thread
	}
	return &hostCodex{fakeCodex: newFakeCodex(), threads: threads, reads: reads}
}

func (f *hostCodex) ThreadList(context.Context, codex.ThreadListParams) (codex.ThreadListResult, error) {
	f.hostMu.Lock()
	defer f.hostMu.Unlock()
	return codex.ThreadListResult{Data: append([]codex.Thread(nil), f.threads...)}, nil
}

func (f *hostCodex) ThreadRead(_ context.Context, params codex.ThreadReadParams) (codex.Thread, error) {
	f.hostMu.Lock()
	defer f.hostMu.Unlock()
	thread, ok := f.reads[params.ThreadID]
	if !ok {
		return codex.Thread{}, fmt.Errorf("thread %s not found", params.ThreadID)
	}
	return thread, nil
}

func (f *hostCodex) ThreadFork(_ context.Context, params codex.ThreadForkParams) (codex.Thread, error) {
	f.hostMu.Lock()
	defer f.hostMu.Unlock()
	f.lastFork = params
	source, ok := f.reads[params.ThreadID]
	if !ok {
		return codex.Thread{}, fmt.Errorf("thread %s not found", params.ThreadID)
	}
	forked := source
	forked.ID = "thread-managed-fork"
	forked.ForkedFromID = source.ID
	forked.Source = json.RawMessage(`"appServer"`)
	forked.Status = codex.ThreadStatus{Type: "idle"}
	f.reads[forked.ID] = forked
	f.threads = append([]codex.Thread{forked}, f.threads...)
	return forked, nil
}

func (f *hostCodex) ThreadUnsubscribe(_ context.Context, params codex.ThreadUnsubscribeParams) (codex.ThreadUnsubscribeResult, error) {
	f.hostMu.Lock()
	f.released = append(f.released, params.ThreadID)
	f.hostMu.Unlock()
	return codex.ThreadUnsubscribeResult{Status: "unsubscribed"}, nil
}

func TestHostSessionsKeepExternalThreadsReadOnlyUntilFork(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.Mode = config.CodexModeHost
	cfg.Codex.ApprovalsReviewer = "auto_review"
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace missing")
	}
	external := codex.Thread{
		ID: "thread-external", CWD: workspace, Preview: "continue existing CLI task",
		Source: json.RawMessage(`"cli"`), Status: codex.ThreadStatus{Type: "notLoaded"},
		UpdatedAt: time.Now().Unix(),
	}
	outside := codex.Thread{
		ID: "thread-outside", CWD: filepath.Dir(workspace), Preview: "outside secret",
		Source: json.RawMessage(`"cli"`), Status: codex.ThreadStatus{Type: "notLoaded"},
		UpdatedAt: time.Now().Unix(),
	}
	client := newHostCodex(external, outside)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	send := func(eventID, text string) {
		t.Helper()
		if err := service.HandleMessage(context.Background(), Message{
			EventID: eventID, MessageID: "message-" + eventID, ChatID: "chat-1",
			SenderOpenID: "ou_allowed", ChatType: "p2p", Text: text,
		}); err != nil {
			t.Fatal(err)
		}
	}

	send("sessions", "/sessions")
	replies := messengerReplies(messenger)
	if len(replies) != 1 || !strings.Contains(replies[0], "continue existing CLI task") ||
		!strings.Contains(replies[0], "[只读]") || !strings.Contains(replies[0], "外部 CLI/Desktop") ||
		strings.Contains(replies[0], "[未加载]") || strings.Contains(replies[0], "outside secret") {
		t.Fatalf("/sessions reply = %#v", replies)
	}

	send("select", "/session 1")
	session, ok := state.GetSession("chat-1", "ou_allowed")
	if !ok || session.ThreadID != external.ID || session.ThreadControls[external.ID] != "" {
		t.Fatalf("selected session = %#v", session)
	}

	send("watch-external", "/watch on")
	replies = messengerReplies(messenger)
	if !strings.Contains(replies[len(replies)-1], "无法可靠读取 live 状态") {
		t.Fatalf("external /watch reply = %q", replies[len(replies)-1])
	}

	send("prompt-external", "continue safely")
	if len(state.ListTasks()) != 0 {
		t.Fatal("external read-only thread started a task")
	}
	replies = messengerReplies(messenger)
	if !strings.Contains(replies[len(replies)-1], "外部只读会话") {
		t.Fatalf("external prompt reply = %q", replies[len(replies)-1])
	}

	send("fork", "/fork")
	session, ok = state.GetSession("chat-1", "ou_allowed")
	if !ok || session.ThreadID != "thread-managed-fork" || session.ThreadControls[session.ThreadID] != domain.ThreadControlManaged {
		t.Fatalf("forked session = %#v", session)
	}
	client.hostMu.Lock()
	lastFork := client.lastFork
	client.hostMu.Unlock()
	if lastFork.ThreadID != external.ID || lastFork.CWD != workspace || lastFork.ApprovalPolicy != cfg.Codex.ApprovalPolicy ||
		lastFork.ApprovalsReviewer != codex.ApprovalsReviewerAutoReview || lastFork.Sandbox != cfg.Codex.Sandbox {
		t.Fatalf("ThreadFork params = %#v", lastFork)
	}

	send("watch-managed", "/watch on")
	session, _ = state.GetSession("chat-1", "ou_allowed")
	if !session.WatchEnabled {
		t.Fatal("managed session watchdog was not enabled")
	}
	history := domain.Task{
		ID: "task-history", ChatID: "chat-1", RequesterOpenID: "ou_allowed", ChatType: "p2p",
		Workspace: cfg.DefaultWorkspace, Prompt: "managed history", ThreadID: session.ThreadID,
		Status: domain.TaskCompleted, CreatedAt: time.Now().Add(-time.Minute), UpdatedAt: time.Now(),
	}
	if err := state.SaveTask(history); err != nil {
		t.Fatal(err)
	}

	send("release", "/release")
	session, _ = state.GetSession("chat-1", "ou_allowed")
	if session.ThreadControls[session.ThreadID] != domain.ThreadControlReleased || session.WatchEnabled {
		t.Fatalf("released session = %#v", session)
	}
	client.hostMu.Lock()
	released := append([]string(nil), client.released...)
	client.hostMu.Unlock()
	if len(released) != 1 || released[0] != "thread-managed-fork" {
		t.Fatalf("unsubscribed threads = %#v", released)
	}

	send("new-after-release", "/new")
	if service.threadManagedBy("chat-1", "ou_allowed", cfg.DefaultWorkspace, "thread-managed-fork") {
		t.Fatal("released thread regained ownership after /new")
	}
	send("resume-released", "/resume 1")
	session, _ = state.GetSession("chat-1", "ou_allowed")
	if session.ThreadID != "thread-managed-fork" || session.ThreadControls[session.ThreadID] != domain.ThreadControlReleased {
		t.Fatalf("resumed released session = %#v", session)
	}
	replies = messengerReplies(messenger)
	if !strings.Contains(replies[len(replies)-1], "外部只读") {
		t.Fatalf("released /resume reply = %q", replies[len(replies)-1])
	}
	send("prompt-released", "continue released thread")
	if tasks := state.ListTasks(); len(tasks) != 1 {
		t.Fatalf("released thread prompt created tasks: %#v", tasks)
	}
}

func TestHostSessionsAuthorizeUsingThreadReadMetadata(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.Mode = config.CodexModeHost
	workspace, _ := cfg.Workspace(cfg.DefaultWorkspace)
	listed := codex.Thread{
		ID: "thread-spoofed-cwd", CWD: workspace, Preview: "outside session title must stay hidden",
		Source: json.RawMessage(`"cli"`), Status: codex.ThreadStatus{Type: "notLoaded"},
	}
	client := newHostCodex(listed)
	read := listed
	read.CWD = filepath.Dir(workspace)
	client.reads[listed.ID] = read
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	if err := service.HandleMessage(context.Background(), Message{
		EventID: "sessions-spoofed", MessageID: "message-sessions-spoofed", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "/sessions",
	}); err != nil {
		t.Fatal(err)
	}
	replies := messengerReplies(messenger)
	if len(replies) != 1 || strings.Contains(replies[0], listed.Preview) ||
		!strings.Contains(replies[0], "允许的项目范围内没有宿主 Codex 会话") {
		t.Fatalf("/sessions leaked unverified list metadata: %#v", replies)
	}
}

func TestHostSessionSwitchSelectsTargetBackgroundTask(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.Mode = config.CodexModeHost
	workspace, _ := cfg.Workspace(cfg.DefaultWorkspace)
	base := time.Now().UTC()
	threadA := codex.Thread{ID: "thread-a", CWD: workspace, Preview: "task A", Status: codex.ThreadStatus{Type: "active"}}
	threadB := codex.Thread{ID: "thread-b", CWD: workspace, Preview: "task B", Status: codex.ThreadStatus{Type: "active"}}
	client := newHostCodex(threadA, threadB)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	for _, task := range []domain.Task{
		{ID: "task-a", ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace, ThreadID: threadA.ID, Status: domain.TaskRunning, CreatedAt: base, UpdatedAt: base},
		{ID: "task-b", ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace, ThreadID: threadB.ID, Status: domain.TaskRunning, CreatedAt: base, UpdatedAt: base},
	} {
		if err := state.SaveTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if err := state.SaveSession(domain.Session{
		ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace,
		ThreadID: threadA.ID, ActiveTaskID: "task-a", UpdatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}
	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	send := func(eventID, text string) {
		t.Helper()
		if err := service.HandleMessage(context.Background(), Message{
			EventID: eventID, MessageID: "message-" + eventID, ChatID: "chat-1",
			SenderOpenID: "ou_allowed", ChatType: "p2p", Text: text,
		}); err != nil {
			t.Fatal(err)
		}
	}

	send("sessions-background", "/sessions")
	send("select-background", "/session 2")
	session, ok := state.GetSession("chat-1", "ou_allowed")
	if !ok || session.ThreadID != threadB.ID || session.ActiveTaskID != "task-b" {
		t.Fatalf("selected background session = %#v, ok=%v", session, ok)
	}
	taskA, _ := state.GetTask("task-a")
	if taskA.Status != domain.TaskRunning {
		t.Fatalf("switching sessions changed task A: %#v", taskA)
	}
	replies := messengerReplies(messenger)
	if !strings.Contains(replies[len(replies)-1], "任务仍在运行") {
		t.Fatalf("/session background reply = %q", replies[len(replies)-1])
	}
}

func TestHostStatusExplainsNotLoadedIsNotExternalProcessStatus(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.Mode = config.CodexModeHost
	workspace, _ := cfg.Workspace(cfg.DefaultWorkspace)
	thread := codex.Thread{
		ID: "thread-external", CWD: workspace, Source: json.RawMessage(`"vscode"`),
		Status: codex.ThreadStatus{Type: "notLoaded"}, UpdatedAt: time.Now().Unix(),
		Turns: []codex.ThreadTurn{{ID: "turn-1", Status: "completed"}},
	}
	client := newHostCodex(thread)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	if err := state.SaveSession(domain.Session{
		ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace,
		ThreadID: thread.ID, UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := service.HandleMessage(context.Background(), Message{
		EventID: "status", MessageID: "message-status", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "/status",
	}); err != nil {
		t.Fatal(err)
	}
	replies := messengerReplies(messenger)
	if len(replies) != 1 || !strings.Contains(replies[0], "外部只读") ||
		!strings.Contains(replies[0], "无法据此判断另一个 CLI/Desktop") || !strings.Contains(replies[0], "最后 turn：completed") {
		t.Fatalf("/status reply = %#v", replies)
	}
}

func TestWatchdogAlertsOncePerCooldown(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.Mode = config.CodexModeHost
	workspace, _ := cfg.Workspace(cfg.DefaultWorkspace)
	thread := codex.Thread{ID: "thread-managed", CWD: workspace, Status: codex.ThreadStatus{Type: "idle"}}
	client := newHostCodex(thread)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	base := time.Date(2026, 7, 20, 12, 0, 0, 0, time.Local)
	task := domain.Task{
		ID: "task-running", ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace,
		ThreadID: thread.ID, Status: domain.TaskRunning, CreatedAt: base.Add(-20 * time.Minute), UpdatedAt: base.Add(-20 * time.Minute),
	}
	if err := state.SaveTask(task); err != nil {
		t.Fatal(err)
	}
	if err := state.SaveSession(domain.Session{
		ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace,
		ThreadID: thread.ID, ThreadControls: map[string]domain.ThreadControlState{
			thread.ID: domain.ThreadControlManaged,
		}, ActiveTaskID: task.ID, WatchEnabled: true, UpdatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}
	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	current := base
	service.now = func() time.Time { return current }
	service.runtimes[task.ID] = &taskRuntime{taskID: task.ID, lastActivityAt: base.Add(-11 * time.Minute)}

	if err := service.checkWatchdogs(context.Background()); err != nil {
		t.Fatal(err)
	}
	messenger.mu.Lock()
	texts := append([]string(nil), messenger.texts...)
	messenger.mu.Unlock()
	if len(texts) != 1 || !strings.Contains(texts[0], "监控不会自动发送") {
		t.Fatalf("watchdog texts = %#v", texts)
	}
	if err := service.checkWatchdogs(context.Background()); err != nil {
		t.Fatal(err)
	}
	messenger.mu.Lock()
	count := len(messenger.texts)
	messenger.mu.Unlock()
	if count != 1 {
		t.Fatalf("watchdog sent %d alerts inside cooldown, want 1", count)
	}
	current = current.Add(service.watchdogCooldown + time.Minute)
	if err := service.checkWatchdogs(context.Background()); err != nil {
		t.Fatal(err)
	}
	messenger.mu.Lock()
	count = len(messenger.texts)
	messenger.mu.Unlock()
	if count != 2 {
		t.Fatalf("watchdog sent %d alerts after cooldown, want 2", count)
	}
}

type blockingReadHostCodex struct {
	*hostCodex
	started chan struct{}
	release chan struct{}
	result  codex.Thread
	once    sync.Once
}

func (f *blockingReadHostCodex) ThreadRead(ctx context.Context, _ codex.ThreadReadParams) (codex.Thread, error) {
	f.once.Do(func() { close(f.started) })
	select {
	case <-f.release:
		return f.result, nil
	case <-ctx.Done():
		return codex.Thread{}, ctx.Err()
	}
}

type contextAwareMessenger struct {
	*fakeMessenger
}

func (f *contextAwareMessenger) SendText(ctx context.Context, chatID, notificationID, text string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return f.fakeMessenger.SendText(ctx, chatID, notificationID, text)
	}
}

func TestWatchdogDoesNotAlertAfterWatchOffReturns(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.Mode = config.CodexModeHost
	workspace, _ := cfg.Workspace(cfg.DefaultWorkspace)
	thread := codex.Thread{
		ID: "thread-managed", CWD: workspace, Status: codex.ThreadStatus{Type: "systemError"},
	}
	client := &blockingReadHostCodex{
		hostCodex: newHostCodex(thread), started: make(chan struct{}), release: make(chan struct{}), result: thread,
	}
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	if err := state.SaveSession(domain.Session{
		ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace,
		ThreadID: thread.ID, ThreadControls: map[string]domain.ThreadControlState{
			thread.ID: domain.ThreadControlManaged,
		}, WatchEnabled: true, UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	checkDone := make(chan error, 1)
	go func() { checkDone <- service.checkWatchdogs(context.Background()) }()
	<-client.started
	if err := service.HandleMessage(context.Background(), Message{
		EventID: "watch-off", MessageID: "message-watch-off", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "/watch off",
	}); err != nil {
		t.Fatal(err)
	}
	close(client.release)
	if err := <-checkDone; err != nil {
		t.Fatal(err)
	}
	messenger.mu.Lock()
	defer messenger.mu.Unlock()
	if len(messenger.texts) != 0 {
		t.Fatalf("watchdog sent stale alerts after /watch off: %#v", messenger.texts)
	}
}

func TestWatchdogProbeTimeoutStillUsesLiveNotificationContext(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.Mode = config.CodexModeHost
	workspace, _ := cfg.Workspace(cfg.DefaultWorkspace)
	thread := codex.Thread{ID: "thread-managed", CWD: workspace, Status: codex.ThreadStatus{Type: "idle"}}
	client := &blockingReadHostCodex{
		hostCodex: newHostCodex(thread), started: make(chan struct{}), release: make(chan struct{}), result: thread,
	}
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	if err := state.SaveSession(domain.Session{
		ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace,
		ThreadID: thread.ID, ThreadControls: map[string]domain.ThreadControlState{
			thread.ID: domain.ThreadControlManaged,
		}, WatchEnabled: true, UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	messenger := &contextAwareMessenger{fakeMessenger: &fakeMessenger{}}
	service, err := NewService(context.Background(), cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	service.watchdogProbe = 5 * time.Millisecond
	service.watchdogNotify = time.Second
	if err := service.checkWatchdogs(context.Background()); err != nil {
		t.Fatal(err)
	}
	messenger.mu.Lock()
	defer messenger.mu.Unlock()
	if len(messenger.texts) != 1 || !strings.Contains(messenger.texts[0], "读取托管会话状态失败") {
		t.Fatalf("watchdog timeout alerts = %#v", messenger.texts)
	}
}

func TestThreadOwnershipFailsClosedOnConflictingManagedSession(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.Mode = config.CodexModeHost
	threadID := "thread-conflict"
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	for _, session := range []domain.Session{
		{
			ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace,
			ThreadControls: map[string]domain.ThreadControlState{threadID: domain.ThreadControlManaged},
		},
		{
			ChatID: "chat-2", RequesterOpenID: "ou_other", Workspace: cfg.DefaultWorkspace,
			ThreadControls: map[string]domain.ThreadControlState{threadID: domain.ThreadControlManaged},
		},
	} {
		if err := state.SaveSession(session); err != nil {
			t.Fatal(err)
		}
	}
	service, err := NewService(context.Background(), cfg, state, newHostCodex(), &fakeMessenger{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if service.threadManagedBy("chat-1", "ou_allowed", cfg.DefaultWorkspace, threadID) {
		t.Fatal("conflicting per-thread ownership was treated as managed")
	}
}
