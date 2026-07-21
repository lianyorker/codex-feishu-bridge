package bridge

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/codex"
	"github.com/lianyorker/codex-feishu-bridge/internal/config"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	"github.com/lianyorker/codex-feishu-bridge/internal/store"
)

func TestTaskListSnapshotKeepsNumericReferenceStable(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	now := time.Now().UTC()
	session := domain.Session{
		ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace, UpdatedAt: now,
	}
	if err := state.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	newest := domain.Task{
		ID: "task_newest_1234567890", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, Prompt: "newest session", ThreadID: "thread-newest",
		Status: domain.TaskCompleted, CreatedAt: now.Add(-time.Minute), UpdatedAt: now,
	}
	older := domain.Task{
		ID: "task_older_12345678901", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, Prompt: "older session", ThreadID: "thread-older",
		Status: domain.TaskCompleted, CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
	}
	for _, task := range []domain.Task{older, newest} {
		if err := state.SaveTask(task); err != nil {
			t.Fatal(err)
		}
	}
	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, newFakeCodex(), messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	sendTaskCenterMessage(t, service, "list-all", "/tasks all")
	messenger.mu.Lock()
	views := append([]domain.TaskListView(nil), messenger.taskLists...)
	messenger.mu.Unlock()
	if len(views) != 1 || len(views[0].Options) != 2 || views[0].Options[0].TaskID != newest.ID {
		t.Fatalf("task list view = %#v", views)
	}
	if err := state.UpdateTask(older.ID, func(current *domain.Task) error {
		current.UpdatedAt = now.Add(time.Hour)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sendTaskCenterMessage(t, service, "status-snapshot-one", "/status 1")
	replies := messengerReplies(messenger)
	if !strings.Contains(replies[len(replies)-1], "会话名称：newest session") ||
		strings.Contains(replies[len(replies)-1], "older session") {
		t.Fatalf("numeric status did not use the saved snapshot: %q", replies[len(replies)-1])
	}

	key := taskListingKey(session.ChatID, session.RequesterOpenID)
	service.mu.Lock()
	listing := service.taskListings[key]
	listing.ExpiresAt = service.now().Add(-time.Second)
	service.taskListings[key] = listing
	service.mu.Unlock()
	sendTaskCenterMessage(t, service, "status-expired-list", "/status 1")
	replies = messengerReplies(messenger)
	if replies[len(replies)-1] != "任务列表不存在或已过期，请重新使用 /tasks。" {
		t.Fatalf("expired task listing reply = %q", replies[len(replies)-1])
	}
}

func TestTaskSelectionKeepsReleasedHostThreadReadOnly(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.Mode = config.CodexModeHost
	workspace, _ := cfg.Workspace(cfg.DefaultWorkspace)
	thread := codex.Thread{
		ID: "thread-managed", Name: "host session", CWD: workspace,
		Status: codex.ThreadStatus{Type: "notLoaded"}, UpdatedAt: time.Now().Unix(),
	}
	client := newHostCodex(thread)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	now := time.Now().UTC()
	session := domain.Session{
		ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace, UpdatedAt: now,
	}
	if err := state.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	task := domain.Task{
		ID: "task_host_1234567890", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, Prompt: "managed host task", ThreadID: thread.ID,
		Status: domain.TaskCompleted, CreatedAt: now.Add(-time.Minute), UpdatedAt: now,
	}
	if err := state.SaveTask(task); err != nil {
		t.Fatal(err)
	}
	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	sendTaskCenterMessage(t, service, "host-task-list", "/tasks all")
	sendTaskCenterMessage(t, service, "host-task-select", "/task 1")
	selected, ok := state.GetSession(session.ChatID, session.RequesterOpenID)
	if !ok || selected.ThreadID != thread.ID || selected.ThreadControls[thread.ID] != domain.ThreadControlManaged {
		t.Fatalf("managed task selection = %#v, ok=%v", selected, ok)
	}
	replies := messengerReplies(messenger)
	if !strings.Contains(replies[len(replies)-1], "继续发送消息即可") {
		t.Fatalf("managed task selection reply = %q", replies[len(replies)-1])
	}

	if err := state.UpdateSession(session.ChatID, session.RequesterOpenID, func(current *domain.Session) error {
		setThreadControl(current, thread.ID, domain.ThreadControlReleased)
		current.ThreadID = ""
		current.ActiveTaskID = ""
		current.UpdatedAt = now.Add(time.Minute)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sendTaskCenterMessage(t, service, "released-task-list", "/tasks all")
	sendTaskCenterMessage(t, service, "released-task-select", "/task 1")
	selected, _ = state.GetSession(session.ChatID, session.RequesterOpenID)
	if selected.ThreadID != thread.ID || selected.ThreadControls[thread.ID] != domain.ThreadControlReleased {
		t.Fatalf("released task selection changed control = %#v", selected)
	}
	replies = messengerReplies(messenger)
	if !strings.Contains(replies[len(replies)-1], "外部只读") || !strings.Contains(replies[len(replies)-1], "/fork") {
		t.Fatalf("released task selection reply = %q", replies[len(replies)-1])
	}
}

func TestTaskCenterCardActionsRevalidateLiveTask(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	now := time.Now().UTC()
	session := domain.Session{
		ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace, UpdatedAt: now,
	}
	if err := state.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	task := domain.Task{
		ID: "task_action_123456789", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, Prompt: "card action task", ThreadID: "thread-action",
		Status: domain.TaskRunning, CreatedAt: now.Add(-time.Minute), UpdatedAt: now,
	}
	if err := state.SaveTask(task); err != nil {
		t.Fatal(err)
	}
	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, newFakeCodex(), messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	status, err := service.HandleCardAction(context.Background(), CardAction{
		EventID: "task-status-action", ChatID: task.ChatID, MessageID: "task-list-card",
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, Action: actionTaskStatus,
	})
	if err != nil || status.Message != "状态已发送" || status.ToastType != actionToastSuccess {
		t.Fatalf("task status action = (%+v, %v)", status, err)
	}
	messenger.mu.Lock()
	texts := append([]string(nil), messenger.texts...)
	messenger.mu.Unlock()
	if len(texts) != 1 || !strings.Contains(texts[0], "会话名称：card action task") {
		t.Fatalf("task status messages = %#v", texts)
	}

	switched, err := service.HandleCardAction(context.Background(), CardAction{
		EventID: "task-switch-action", ChatID: task.ChatID, MessageID: "task-list-card",
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, Action: actionTaskSwitch,
	})
	if err != nil || !strings.Contains(switched.Message, "任务仍在运行") {
		t.Fatalf("task switch action = (%+v, %v)", switched, err)
	}
	selected, _ := state.GetSession(task.ChatID, task.RequesterOpenID)
	if selected.ThreadID != task.ThreadID || selected.ActiveTaskID != task.ID {
		t.Fatalf("task switch session = %#v", selected)
	}

	denied, err := service.HandleCardAction(context.Background(), CardAction{
		EventID: "task-cancel-wrong-chat", ChatID: "other-chat", MessageID: "task-list-card",
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, Action: actionTaskCancel,
	})
	if err != nil || !strings.Contains(denied.Message, "无权访问") || denied.ToastType != actionToastError {
		t.Fatalf("cross-chat task cancel = (%+v, %v)", denied, err)
	}

	canceled, err := service.HandleCardAction(context.Background(), CardAction{
		EventID: "task-cancel-action", ChatID: task.ChatID, MessageID: "task-list-card",
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, Action: actionTaskCancel,
	})
	if err != nil || canceled.Message != "已清理中断的任务状态" || canceled.ToastType != actionToastSuccess {
		t.Fatalf("task cancel action = (%+v, %v)", canceled, err)
	}
	finished, _ := state.GetTask(task.ID)
	if finished.Status != domain.TaskInterrupted {
		t.Fatalf("task after task-center cancel = %+v", finished)
	}
}

func sendTaskCenterMessage(t *testing.T, service *Service, eventID, text string) {
	t.Helper()
	if err := service.HandleMessage(context.Background(), Message{
		EventID: eventID, MessageID: "message-" + eventID, ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: text,
	}); err != nil {
		t.Fatal(err)
	}
}
