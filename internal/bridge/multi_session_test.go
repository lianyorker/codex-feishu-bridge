package bridge

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/lianyorker/codex-feishu-bridge/internal/codex"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	"github.com/lianyorker/codex-feishu-bridge/internal/store"
)

func TestServiceRunsAndCancelsBackgroundTasksByID(t *testing.T) {
	cfg := testConfig(t)
	cfg.MaxConcurrentTasks = 2
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	client := newFakeCodex()
	messenger := &fakeMessenger{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service, err := NewService(ctx, cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = service.Run(ctx) }()

	send := func(eventID, text string) {
		t.Helper()
		if err := service.HandleMessage(ctx, Message{
			EventID: eventID, MessageID: "message-" + eventID, ChatID: "chat-1",
			SenderOpenID: "ou_allowed", ChatType: "p2p", Text: text,
		}); err != nil {
			t.Fatal(err)
		}
	}
	waitTask := func(eventID string) domain.Task {
		t.Helper()
		taskID := stableID("task", eventID)
		var task domain.Task
		waitFor(t, func() bool {
			current, ok := state.GetTask(taskID)
			if !ok || current.Status != domain.TaskRunning || current.ThreadID == "" || current.TurnID == "" {
				return false
			}
			task = current
			return true
		})
		return task
	}

	send("background-a", "run task A")
	taskA := waitTask("background-a")
	send("new-for-b", "/new")
	session, ok := state.GetSession("chat-1", "ou_allowed")
	if !ok || session.ThreadID != "" || session.ActiveTaskID != "" {
		t.Fatalf("/new did not detach task A from the selected cursor: %#v, ok=%v", session, ok)
	}
	currentA, _ := state.GetTask(taskA.ID)
	if currentA.Status != domain.TaskRunning {
		t.Fatalf("/new interrupted task A: %#v", currentA)
	}

	send("background-b", "run task B")
	taskB := waitTask("background-b")
	session, _ = state.GetSession("chat-1", "ou_allowed")
	if session.ThreadID != taskB.ThreadID || session.ActiveTaskID != taskB.ID {
		t.Fatalf("task B was not selected: session=%#v task=%#v", session, taskB)
	}

	send("list-background", "/tasks")
	send("status-background-a", "/status 2")
	messenger.mu.Lock()
	taskLists := append([]domain.TaskListView(nil), messenger.taskLists...)
	messenger.mu.Unlock()
	if len(taskLists) != 1 || len(taskLists[0].Options) != 2 ||
		taskLists[0].Options[0].TaskID != taskB.ID || taskLists[0].Options[1].TaskID != taskA.ID {
		t.Fatalf("/tasks card did not list both active tasks: %#v", taskLists)
	}
	replies := messengerReplies(messenger)
	if len(replies) == 0 || !strings.Contains(replies[len(replies)-1], "会话名称：run task A") ||
		!strings.Contains(replies[len(replies)-1], "执行中") {
		t.Fatalf("/status task A reply = %q", replies[len(replies)-1])
	}

	send("cancel-background-a", "/cancel 2")
	client.events <- codex.Event{Kind: codex.EventNotification, Method: "turn/completed", Params: rawJSON(t, map[string]any{
		"threadId": taskA.ThreadID, "turnId": taskA.TurnID,
		"turn": map[string]any{"id": taskA.TurnID, "status": "interrupted"},
	})}
	waitFor(t, func() bool {
		finishedA, okA := state.GetTask(taskA.ID)
		runningB, okB := state.GetTask(taskB.ID)
		current, sessionOK := state.GetSession("chat-1", "ou_allowed")
		return okA && okB && sessionOK &&
			finishedA.Status == domain.TaskCanceled &&
			runningB.Status == domain.TaskRunning &&
			current.ThreadID == taskB.ThreadID &&
			current.ActiveTaskID == taskB.ID
	})

	client.events <- codex.Event{Kind: codex.EventNotification, Method: "turn/completed", Params: rawJSON(t, map[string]any{
		"threadId": taskB.ThreadID, "turnId": taskB.TurnID,
		"turn": map[string]any{"id": taskB.TurnID, "status": "completed"},
	})}
	waitFor(t, func() bool {
		finished, ok := state.GetTask(taskB.ID)
		return ok && finished.Status == domain.TaskCompleted
	})
}
