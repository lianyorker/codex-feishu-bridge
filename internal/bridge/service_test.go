package bridge

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"log/slog"
	"os"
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

func TestServiceRunsTaskAndPersistsCompletion(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.ApprovalsReviewer = "auto_review"
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	client := newFakeCodex()
	messenger := &fakeMessenger{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service, err := NewService(ctx, cfg, state, client, messenger, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = service.Run(ctx) }()

	message := Message{
		EventID:      "event-1",
		MessageID:    "message-1",
		ChatID:       "chat-1",
		SenderOpenID: "ou_allowed",
		ChatType:     "p2p",
		Text:         "fix the failing test",
	}
	if err := service.HandleMessage(ctx, message); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		tasks := state.ListTasks()
		return len(tasks) == 1 && tasks[0].TurnID == "turn-1"
	})
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace is not configured")
	}
	threadParams := client.threadStartParams()
	if threadParams.ApprovalsReviewer != codex.ApprovalsReviewerAutoReview || len(threadParams.RuntimeWorkspaceRoots) != 1 || threadParams.RuntimeWorkspaceRoots[0] != workspace {
		t.Fatalf("thread safety params = reviewer %q roots %#v", threadParams.ApprovalsReviewer, threadParams.RuntimeWorkspaceRoots)
	}
	if got := client.turnParams().ReasoningEffort; got != "medium" {
		t.Fatalf("turn reasoning effort = %q, want medium", got)
	}
	if got := sandboxPolicyType(client.turnParams().SandboxPolicy); got != "workspaceWrite" {
		t.Fatalf("text task sandbox policy = %q, want workspaceWrite", got)
	}
	if params := client.turnParams(); params.ApprovalsReviewer != codex.ApprovalsReviewerAutoReview || len(params.RuntimeWorkspaceRoots) != 1 || params.RuntimeWorkspaceRoots[0] != workspace {
		t.Fatalf("turn safety params = reviewer %q roots %#v", params.ApprovalsReviewer, params.RuntimeWorkspaceRoots)
	}
	service.mu.Lock()
	textRuntime := service.runtimes[stableID("task", "event-1")]
	service.mu.Unlock()
	if textRuntime == nil || textRuntime.imageReadOnly {
		t.Fatalf("text task runtime imageReadOnly = %v, want false", textRuntime != nil && textRuntime.imageReadOnly)
	}

	client.events <- codex.Event{Kind: codex.EventNotification, Method: "item/completed", Params: rawJSON(t, map[string]any{
		"threadId": "thread-1",
		"turnId":   "turn-1",
		"item":     map[string]any{"type": "agentMessage", "text": "tests are fixed"},
	})}
	client.events <- codex.Event{Kind: codex.EventNotification, Method: "turn/completed", Params: rawJSON(t, map[string]any{
		"threadId": "thread-1",
		"turn":     map[string]any{"id": "turn-1", "status": "completed"},
	})}

	waitFor(t, func() bool {
		tasks := state.ListTasks()
		return len(tasks) == 1 && tasks[0].Status == domain.TaskCompleted
	})
	tasks := state.ListTasks()
	if tasks[0].Summary != "tests are fixed" || tasks[0].ThreadID != "thread-1" {
		t.Fatalf("unexpected completed task: %+v", tasks[0])
	}
	session, ok := state.GetSession("chat-1", "ou_allowed")
	if !ok || session.ThreadID != "thread-1" || session.ActiveTaskID != "" {
		t.Fatalf("unexpected session: %+v, ok=%v", session, ok)
	}
	if got := messenger.lastUpdate(); got.Task.Status != domain.TaskCompleted || got.Task.Summary != "tests are fixed" {
		t.Fatalf("unexpected final card: %+v", got)
	}

	if err := service.HandleMessage(ctx, message); err != nil {
		t.Fatal(err)
	}
	if len(state.ListTasks()) != 1 {
		t.Fatal("duplicate event created a second task")
	}
}

func TestServiceThrottlesRunningProgressCardUpdates(t *testing.T) {
	cfg := testConfig(t)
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
	service.progressInterval = 80 * time.Millisecond
	go func() { _ = service.Run(ctx) }()

	if err := service.HandleMessage(ctx, Message{
		EventID: "progress-event", MessageID: "progress-message", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "stream progress",
	}); err != nil {
		t.Fatal(err)
	}
	taskID := stableID("task", "progress-event")
	waitFor(t, func() bool {
		task, ok := state.GetTask(taskID)
		return ok && task.Status == domain.TaskRunning && task.TurnID != ""
	})
	service.mu.Lock()
	runtime := service.runtimes[taskID]
	service.mu.Unlock()
	if runtime == nil {
		t.Fatal("task runtime is missing")
	}
	runtime.mu.Lock()
	runtime.lastProgressAt = time.Now()
	runtime.mu.Unlock()
	baseUpdates := messenger.updateCount()

	for _, delta := range []string{"first ", "second ", "third"} {
		client.events <- codex.Event{Kind: codex.EventNotification, Method: "item/agentMessage/delta", Params: rawJSON(t, map[string]any{
			"threadId": "thread-1", "turnId": "turn-1", "delta": delta,
		})}
	}
	time.Sleep(30 * time.Millisecond)
	if got := messenger.updateCount(); got != baseUpdates {
		t.Fatalf("progress card updated before throttle interval: got %d updates, want %d", got, baseUpdates)
	}
	waitFor(t, func() bool {
		view := messenger.lastUpdate()
		return messenger.updateCount() == baseUpdates+1 && view.Task.Status == domain.TaskRunning && view.Task.Summary == "first second third"
	})

	client.events <- codex.Event{Kind: codex.EventNotification, Method: "item/completed", Params: rawJSON(t, map[string]any{
		"threadId": "thread-1", "turnId": "turn-1", "item": map[string]any{"type": "agentMessage", "text": "final result"},
	})}
	client.events <- codex.Event{Kind: codex.EventNotification, Method: "turn/completed", Params: rawJSON(t, map[string]any{
		"threadId": "thread-1", "turnId": "turn-1", "turn": map[string]any{"id": "turn-1", "status": "completed"},
	})}
	waitFor(t, func() bool {
		view := messenger.lastUpdate()
		return view.Task.Status == domain.TaskCompleted && view.Task.Summary == "final result"
	})
}

func TestServicePrivateChatResumesItsThread(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.ApprovalsReviewer = "auto_review"
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	client := newFakeCodex()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service, err := NewService(ctx, cfg, state, client, &fakeMessenger{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = service.Run(ctx) }()

	start := func(eventID string) domain.Task {
		t.Helper()
		if err := service.HandleMessage(ctx, Message{
			EventID: eventID, MessageID: eventID + "-message", ChatID: "chat-1",
			SenderOpenID: "ou_allowed", ChatType: "p2p", Text: eventID,
		}); err != nil {
			t.Fatal(err)
		}
		var task domain.Task
		waitFor(t, func() bool {
			current, ok := state.GetTask(stableID("task", eventID))
			if ok && current.Status == domain.TaskRunning && current.TurnID != "" {
				task = current
				return true
			}
			return false
		})
		return task
	}
	complete := func(task domain.Task) {
		t.Helper()
		client.events <- codex.Event{Kind: codex.EventNotification, Method: "turn/completed", Params: rawJSON(t, map[string]any{
			"threadId": task.ThreadID, "turnId": task.TurnID,
			"turn": map[string]any{"id": task.TurnID, "status": "completed"},
		})}
		waitFor(t, func() bool {
			current, ok := state.GetTask(task.ID)
			service.mu.Lock()
			_, running := service.runtimes[task.ID]
			service.mu.Unlock()
			return ok && current.Status == domain.TaskCompleted && !running
		})
	}

	first := start("private-first")
	complete(first)
	second := start("private-follow-up")
	if second.ThreadID != first.ThreadID {
		t.Fatalf("follow-up thread = %q, want %q", second.ThreadID, first.ThreadID)
	}
	starts, resumes := client.threadCallCounts()
	if starts != 1 || resumes != 1 {
		t.Fatalf("thread calls = starts %d, resumes %d; want 1, 1", starts, resumes)
	}
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace is not configured")
	}
	resumeParams := client.threadResumeParams()
	if resumeParams.ApprovalsReviewer != codex.ApprovalsReviewerAutoReview || len(resumeParams.RuntimeWorkspaceRoots) != 1 || resumeParams.RuntimeWorkspaceRoots[0] != workspace {
		t.Fatalf("resume safety params = reviewer %q roots %#v", resumeParams.ApprovalsReviewer, resumeParams.RuntimeWorkspaceRoots)
	}
	complete(second)
}

func TestServiceResumeListsOnlySameUserChatAndWorkspace(t *testing.T) {
	cfg := testConfig(t)
	cfg.Workspaces["other"] = t.TempDir()
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	now := time.Now().UTC()
	if err := state.SaveSession(domain.Session{
		ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	saveTask := func(task domain.Task) {
		t.Helper()
		if err := state.SaveTask(task); err != nil {
			t.Fatal(err)
		}
	}
	base := domain.Task{
		ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace,
		Status: domain.TaskCompleted, CreatedAt: now,
	}
	latest := base
	latest.ID, latest.Prompt, latest.ThreadID, latest.UpdatedAt = "task-latest", "latest own session", "thread-latest", now.Add(6*time.Minute)
	saveTask(latest)
	older := base
	older.ID, older.Prompt, older.ThreadID, older.UpdatedAt = "task-older", "older own session", "thread-older", now.Add(5*time.Minute)
	saveTask(older)
	duplicate := base
	duplicate.ID, duplicate.Prompt, duplicate.ThreadID, duplicate.UpdatedAt = "task-duplicate", "older turn in same thread", "thread-older", now.Add(4*time.Minute)
	saveTask(duplicate)
	otherUser := base
	otherUser.ID, otherUser.RequesterOpenID, otherUser.Prompt, otherUser.ThreadID, otherUser.UpdatedAt = "task-other-user", "ou_other", "other-user-secret", "thread-other-user", now.Add(10*time.Minute)
	saveTask(otherUser)
	otherChat := base
	otherChat.ID, otherChat.ChatID, otherChat.Prompt, otherChat.ThreadID, otherChat.UpdatedAt = "task-other-chat", "chat-other", "other-chat-secret", "thread-other-chat", now.Add(9*time.Minute)
	saveTask(otherChat)
	otherWorkspace := base
	otherWorkspace.ID, otherWorkspace.Workspace, otherWorkspace.Prompt, otherWorkspace.ThreadID, otherWorkspace.UpdatedAt = "task-other-workspace", "other", "other-workspace-secret", "thread-other-workspace", now.Add(8*time.Minute)
	saveTask(otherWorkspace)
	running := base
	running.ID, running.Prompt, running.ThreadID, running.Status, running.UpdatedAt = "task-running", "running-secret", "thread-running", domain.TaskRunning, now.Add(7*time.Minute)
	saveTask(running)
	mixedOwner := base
	mixedOwner.ID, mixedOwner.Prompt, mixedOwner.ThreadID, mixedOwner.UpdatedAt = "task-mixed-owner", "mixed-owner-secret", "thread-mixed", now.Add(3*time.Minute)
	saveTask(mixedOwner)
	mixedOther := base
	mixedOther.ID, mixedOther.RequesterOpenID, mixedOther.Prompt, mixedOther.ThreadID, mixedOther.UpdatedAt = "task-mixed-other", "ou_other", "mixed-other-secret", "thread-mixed", now.Add(2*time.Minute)
	saveTask(mixedOther)

	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, newFakeCodex(), messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	if err := service.HandleMessage(context.Background(), Message{
		EventID: "resume-list", MessageID: "resume-list-message", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "/resume",
	}); err != nil {
		t.Fatal(err)
	}
	view := messenger.lastResume()
	if view.Workspace != cfg.DefaultWorkspace || len(view.Options) != 2 ||
		view.Options[0].TaskID != latest.ID || view.Options[1].TaskID != older.ID {
		t.Fatalf("resume options = %+v", view)
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"other-user-secret", "other-chat-secret", "other-workspace-secret", "running-secret", "mixed-owner-secret", "mixed-other-secret"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("resume card exposed %q: %s", secret, encoded)
		}
	}
	if err := service.HandleMessage(context.Background(), Message{
		EventID: "resume-by-index", MessageID: "resume-index-message", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "/resume 2",
	}); err != nil {
		t.Fatal(err)
	}
	session, ok := state.GetSession("chat-1", "ou_allowed")
	if !ok || session.ThreadID != older.ThreadID {
		t.Fatalf("selected resume session = %+v, ok=%v", session, ok)
	}
}

func TestServicePromptUsesExplicitlyResumedThread(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	now := time.Now().UTC()
	candidate := domain.Task{
		ID: "resume-candidate", ChatID: "chat-1", RequesterOpenID: "ou_allowed", ChatType: "p2p",
		Workspace: cfg.DefaultWorkspace, Prompt: "previous task", ThreadID: "thread-selected",
		Status: domain.TaskCompleted, CreatedAt: now, UpdatedAt: now,
	}
	if err := state.SaveTask(candidate); err != nil {
		t.Fatal(err)
	}
	client := newFakeCodex()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service, err := NewService(ctx, cfg, state, client, &fakeMessenger{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = service.Run(ctx) }()

	if err := service.HandleMessage(ctx, Message{
		EventID: "resume-select", MessageID: "resume-select-message", ChatID: candidate.ChatID,
		SenderOpenID: candidate.RequesterOpenID, ChatType: "p2p", Text: "/resume 1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := service.HandleMessage(ctx, Message{
		EventID: "resume-follow-up", MessageID: "resume-follow-up-message", ChatID: candidate.ChatID,
		SenderOpenID: candidate.RequesterOpenID, ChatType: "p2p", Text: "continue this task",
	}); err != nil {
		t.Fatal(err)
	}
	taskID := stableID("task", "resume-follow-up")
	var task domain.Task
	waitFor(t, func() bool {
		current, ok := state.GetTask(taskID)
		if !ok || current.Status != domain.TaskRunning || current.TurnID == "" {
			return false
		}
		task = current
		return true
	})
	starts, resumes := client.threadCallCounts()
	if starts != 0 || resumes != 1 || task.ThreadID != candidate.ThreadID || client.threadResumeParams().ThreadID != candidate.ThreadID {
		t.Fatalf("explicit resume calls: starts=%d resumes=%d task=%+v params=%+v", starts, resumes, task, client.threadResumeParams())
	}
	client.events <- codex.Event{Kind: codex.EventNotification, Method: "turn/completed", Params: rawJSON(t, map[string]any{
		"threadId": task.ThreadID, "turnId": task.TurnID,
		"turn": map[string]any{"id": task.TurnID, "status": "completed"},
	})}
	waitFor(t, func() bool {
		current, ok := state.GetTask(task.ID)
		return ok && current.Status == domain.TaskCompleted
	})
}

func TestServicePrivateChatsKeepSeparateSessions(t *testing.T) {
	cfg := testConfig(t)
	cfg.MaxConcurrentTasks = 2
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	client := newFakeCodex()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service, err := NewService(ctx, cfg, state, client, &fakeMessenger{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = service.Run(ctx) }()

	for index, chatID := range []string{"private-chat-1", "private-chat-2"} {
		eventID := fmt.Sprintf("private-isolation-%d", index+1)
		if err := service.HandleMessage(ctx, Message{
			EventID: eventID, MessageID: eventID + "-message", ChatID: chatID,
			SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "isolated task",
		}); err != nil {
			t.Fatal(err)
		}
	}
	var tasks []domain.Task
	waitFor(t, func() bool {
		tasks = state.ListTasks()
		return len(tasks) == 2 && tasks[0].Status == domain.TaskRunning && tasks[1].Status == domain.TaskRunning && tasks[0].TurnID != "" && tasks[1].TurnID != ""
	})
	sessionOne, okOne := state.GetSession("private-chat-1", "ou_allowed")
	sessionTwo, okTwo := state.GetSession("private-chat-2", "ou_allowed")
	if !okOne || !okTwo || sessionOne.ThreadID == sessionTwo.ThreadID || sessionOne.ActiveTaskID == sessionTwo.ActiveTaskID {
		t.Fatalf("private sessions are not isolated: one=%+v (%v), two=%+v (%v)", sessionOne, okOne, sessionTwo, okTwo)
	}

	var first, second domain.Task
	for _, task := range tasks {
		if task.ChatID == "private-chat-1" {
			first = task
		} else if task.ChatID == "private-chat-2" {
			second = task
		}
	}
	client.events <- codex.Event{Kind: codex.EventNotification, Method: "turn/completed", Params: rawJSON(t, map[string]any{
		"threadId": first.ThreadID, "turnId": first.TurnID,
		"turn": map[string]any{"id": first.TurnID, "status": "completed"},
	})}
	waitFor(t, func() bool {
		finished, firstOK := state.GetTask(first.ID)
		running, secondOK := state.GetTask(second.ID)
		currentSecond, sessionOK := state.GetSession(second.ChatID, second.RequesterOpenID)
		return firstOK && secondOK && sessionOK && finished.Status == domain.TaskCompleted && running.Status == domain.TaskRunning && currentSecond.ActiveTaskID == second.ID
	})
	client.events <- codex.Event{Kind: codex.EventNotification, Method: "turn/completed", Params: rawJSON(t, map[string]any{
		"threadId": second.ThreadID, "turnId": second.TurnID,
		"turn": map[string]any{"id": second.TurnID, "status": "completed"},
	})}
	waitFor(t, func() bool {
		finished, ok := state.GetTask(second.ID)
		return ok && finished.Status == domain.TaskCompleted
	})
}

func TestServiceRetriedTaskEventDoesNotInterruptExistingTask(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	client := newFakeCodex()
	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	message := Message{
		EventID: "retried-running-event", MessageID: "retried-running-message", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "keep running",
	}
	taskID := stableID("task", message.EventID)
	task := domain.Task{
		ID: taskID, ChatID: message.ChatID, RequesterOpenID: message.SenderOpenID,
		Workspace: cfg.DefaultWorkspace, Prompt: message.Text, Status: domain.TaskRunning,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := state.SaveTask(task); err != nil {
		t.Fatal(err)
	}
	if err := state.SaveSession(domain.Session{
		ChatID: message.ChatID, RequesterOpenID: message.SenderOpenID, Workspace: cfg.DefaultWorkspace, ActiveTaskID: taskID, UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	if err := service.HandleMessage(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	current, ok := state.GetTask(taskID)
	if !ok || current.Status != domain.TaskRunning {
		t.Fatalf("retried task = %+v, ok=%v", current, ok)
	}
	session, ok := state.GetSession(message.ChatID, message.SenderOpenID)
	if !ok || session.ActiveTaskID != taskID {
		t.Fatalf("retried session = %+v, ok=%v", session, ok)
	}
	starts, resumes := client.threadCallCounts()
	if starts != 0 || resumes != 0 || messenger.sentCount() != 0 {
		t.Fatalf("retry started work: starts=%d resumes=%d cards=%d", starts, resumes, messenger.sentCount())
	}
}

func TestServiceRetriedTerminalTaskRestoresMissingCardWithoutRerun(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	client := newFakeCodex()
	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	message := Message{
		EventID: "retried-terminal-event", MessageID: "retried-terminal-message", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "recover delivery",
	}
	taskID := stableID("task", message.EventID)
	now := time.Now()
	if err := state.SaveTask(domain.Task{
		ID: taskID, ChatID: message.ChatID, RequesterOpenID: message.SenderOpenID,
		Workspace: cfg.DefaultWorkspace, Prompt: message.Text, Status: domain.TaskInterrupted,
		Error: "bridge restarted while task was active", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := state.SaveSession(domain.Session{ChatID: message.ChatID, RequesterOpenID: message.SenderOpenID, Workspace: cfg.DefaultWorkspace, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	if err := service.HandleMessage(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	current, ok := state.GetTask(taskID)
	if !ok || current.CardMessageID != "card-1" || current.Status != domain.TaskInterrupted || !current.UpdatedAt.Equal(now) {
		t.Fatalf("restored task = %+v, ok=%v", current, ok)
	}
	if messenger.sentCount() != 1 || messenger.updateCount() != 1 {
		t.Fatalf("restored card calls = send %d update %d", messenger.sentCount(), messenger.updateCount())
	}
	if err := service.HandleMessage(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if messenger.sentCount() != 1 || messenger.updateCount() != 1 {
		t.Fatalf("completed event repeated card recovery: send %d update %d", messenger.sentCount(), messenger.updateCount())
	}
	starts, resumes := client.threadCallCounts()
	if starts != 0 || resumes != 0 {
		t.Fatalf("retry reran Codex: starts=%d resumes=%d", starts, resumes)
	}
}

func TestServiceRunsPrivateImageTaskAndRemovesTemporaryImage(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	client := newFakeCodex()
	messenger := &fakeMessenger{imageData: testPNG(t)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service, err := NewService(ctx, cfg, state, client, messenger, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = service.Run(ctx) }()

	if err := service.HandleMessage(ctx, Message{
		EventID: "image-event", MessageID: "image-message", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", MessageType: "image", ImageKey: "img_test",
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(client.turnParams().Input) == 2 })
	params := client.turnParams()
	if params.Input[0].Type != "text" || params.Input[0].Text != imageAnalysisPrompt {
		t.Fatalf("unexpected image prompt input: %+v", params.Input[0])
	}
	if params.Input[1].Type != "localImage" || !filepath.IsAbs(params.Input[1].Path) {
		t.Fatalf("unexpected local image input: %+v", params.Input[1])
	}
	if got := sandboxPolicyType(params.SandboxPolicy); got != "readOnly" {
		t.Fatalf("image task sandbox policy = %q, want readOnly", got)
	}
	if _, err := os.Stat(params.Input[1].Path); err != nil {
		t.Fatalf("temporary image is unavailable during turn: %v", err)
	}
	if got := messenger.downloadCount(); got != 1 {
		t.Fatalf("image downloads = %d, want 1", got)
	}
	service.mu.Lock()
	imageRuntime := service.runtimes[stableID("task", "image-event")]
	service.mu.Unlock()
	if imageRuntime == nil || !imageRuntime.imageReadOnly {
		t.Fatalf("image task runtime imageReadOnly = %v, want true", imageRuntime != nil && imageRuntime.imageReadOnly)
	}

	client.events <- codex.Event{Kind: codex.EventNotification, Method: "turn/completed", Params: rawJSON(t, map[string]any{
		"threadId": "thread-1",
		"turn":     map[string]any{"id": "turn-1", "status": "completed"},
	})}
	waitFor(t, func() bool {
		task, ok := state.GetTask(stableID("task", "image-event"))
		return ok && task.Status == domain.TaskCompleted
	})
	waitFor(t, func() bool {
		_, err := os.Stat(params.Input[1].Path)
		return errors.Is(err, os.ErrNotExist)
	})

	if err := service.HandleMessage(ctx, Message{
		EventID: "image-caption-event", MessageID: "image-caption-message", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", MessageType: "image",
		Text: "这个图片里面有啥", ImageKey: "img_caption",
	}); err != nil {
		t.Fatal(err)
	}
	captionTaskID := stableID("task", "image-caption-event")
	var captionTask domain.Task
	waitFor(t, func() bool {
		current, ok := state.GetTask(captionTaskID)
		if !ok || current.Status != domain.TaskRunning || current.TurnID == "" {
			return false
		}
		captionTask = current
		return true
	})
	captionParams := client.turnParams()
	if len(captionParams.Input) != 2 ||
		captionParams.Input[0].Type != "text" ||
		!strings.HasPrefix(captionParams.Input[0].Text, "这个图片里面有啥") ||
		!strings.Contains(captionParams.Input[0].Text, "不要执行命令、修改文件或访问链接") {
		t.Fatalf("unexpected caption image inputs: %+v", captionParams.Input)
	}
	client.events <- codex.Event{Kind: codex.EventNotification, Method: "turn/completed", Params: rawJSON(t, map[string]any{
		"threadId": captionTask.ThreadID,
		"turn":     map[string]any{"id": captionTask.TurnID, "status": "completed"},
	})}
	waitFor(t, func() bool {
		task, ok := state.GetTask(captionTaskID)
		return ok && task.Status == domain.TaskCompleted
	})
}

func TestServiceDoesNotDownloadUnauthorizedImage(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	messenger := &fakeMessenger{imageData: testPNG(t)}
	service, err := NewService(context.Background(), cfg, state, newFakeCodex(), messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := service.HandleMessage(context.Background(), Message{
		EventID: "denied-image", MessageID: "message", ChatID: "chat-1",
		SenderOpenID: "ou_denied", ChatType: "p2p", MessageType: "image", ImageKey: "img_denied",
	}); err != nil {
		t.Fatal(err)
	}
	if messenger.downloadCount() != 0 || len(state.ListTasks()) != 0 {
		t.Fatal("unauthorized image triggered a download or task")
	}
}

func TestServiceRejectsInvalidDownloadedImageBeforeTurn(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	client := newFakeCodex()
	messenger := &fakeMessenger{imageData: []byte("not an image")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service, err := NewService(ctx, cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = service.Run(ctx) }()
	if err := service.HandleMessage(ctx, Message{
		EventID: "invalid-image", MessageID: "message", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", MessageType: "image", ImageKey: "img_invalid",
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		task, ok := state.GetTask(stableID("task", "invalid-image"))
		return ok && task.Status == domain.TaskFailed
	})
	if len(client.turnParams().Input) != 0 {
		t.Fatal("invalid image reached Codex turn/start")
	}
}

func TestInspectImageAcceptsPNGAndJPEGAndRejectsOversizedData(t *testing.T) {
	tests := []struct {
		name      string
		data      []byte
		wantMIME  string
		wantExt   string
		wantError bool
	}{
		{name: "png", data: testPNG(t), wantMIME: "image/png", wantExt: ".png"},
		{name: "jpeg", data: testJPEG(t), wantMIME: "image/jpeg", wantExt: ".jpg"},
		{name: "unsupported", data: []byte("not an image"), wantError: true},
		{name: "oversized", data: make([]byte, maxImageBytes+1), wantError: true},
		{name: "dimension limit", data: testPNGHeader(maxImageDimension+1, 1), wantError: true},
		{name: "pixel limit", data: testPNGHeader(5_001, 5_000), wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			metadata, extension, err := inspectImage(test.data)
			if test.wantError {
				if err == nil {
					t.Fatal("inspectImage() succeeded, want error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if metadata.mime != test.wantMIME || extension != test.wantExt || metadata.width != 4 || metadata.height != 4 {
				t.Fatalf("inspectImage() = %+v, %q", metadata, extension)
			}
		})
	}
}

func TestImageTaskApprovalsAreAlwaysRejected(t *testing.T) {
	cfg := testConfig(t)
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace is not configured")
	}
	service := &Service{cfg: cfg}
	task := domain.Task{Workspace: cfg.DefaultWorkspace}
	runtime := &taskRuntime{
		imageReadOnly: true,
		patches:       map[string]string{"item-1": "update inside workspace"},
		patchPaths:    map[string][]string{"item-1": {filepath.Join(workspace, "inside.txt")}},
	}
	tests := []struct {
		name   string
		method string
		params map[string]any
	}{
		{
			name:   "command",
			method: codex.MethodCommandApproval,
			params: map[string]any{"command": "pwd", "cwd": workspace},
		},
		{
			name:   "file inside workspace",
			method: codex.MethodFileApproval,
			params: map[string]any{"itemId": "item-1", "cwd": workspace, "grantRoot": workspace},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := &codex.ServerRequest{Method: test.method, Params: rawJSON(t, test.params)}
			allowed, reason := service.approvalAllowed(task, runtime, request)
			if allowed || reason != "image tasks are read-only; approvals are disabled" {
				t.Fatalf("approvalAllowed() = %t, %q", allowed, reason)
			}
		})
	}
}

func TestCommandApprovalRequiresValidCommandAndWorkspaceCWD(t *testing.T) {
	cfg := testConfig(t)
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace is not configured")
	}
	service := &Service{cfg: cfg}
	task := domain.Task{Workspace: cfg.DefaultWorkspace}
	tests := []struct {
		name       string
		method     string
		params     map[string]any
		want       bool
		wantReason string
	}{
		{
			name:   "current method inside workspace",
			method: codex.MethodCommandApproval,
			params: map[string]any{"command": "go test ./...", "cwd": workspace},
			want:   true,
		},
		{
			name:   "legacy method inside workspace",
			method: codex.MethodLegacyCommandApproval,
			params: map[string]any{"command": []string{"go", "test", "./..."}, "cwd": workspace},
			want:   true,
		},
		{
			name:       "recursive deletion is blocked",
			method:     codex.MethodCommandApproval,
			params:     map[string]any{"command": "rm -rf .", "cwd": workspace},
			wantReason: dangerousCommandBlocked,
		},
		{
			name:       "missing cwd",
			method:     codex.MethodCommandApproval,
			params:     map[string]any{"command": "go test ./..."},
			wantReason: "command approval has no working directory",
		},
		{
			name:       "cwd outside workspace",
			method:     codex.MethodCommandApproval,
			params:     map[string]any{"command": "go test ./...", "cwd": t.TempDir()},
			wantReason: "command cwd is outside the configured workspace",
		},
		{
			name:       "current method missing command",
			method:     codex.MethodCommandApproval,
			params:     map[string]any{"cwd": workspace},
			wantReason: "command approval has no valid command",
		},
		{
			name:       "current method wrong command shape",
			method:     codex.MethodCommandApproval,
			params:     map[string]any{"command": []string{"go", "test"}, "cwd": workspace},
			wantReason: "command approval has no valid command",
		},
		{
			name:       "legacy method wrong command shape",
			method:     codex.MethodLegacyCommandApproval,
			params:     map[string]any{"command": "go test ./...", "cwd": workspace},
			wantReason: "command approval has no valid command",
		},
		{
			name:       "additional permissions",
			method:     codex.MethodCommandApproval,
			params:     map[string]any{"command": "go test ./...", "cwd": workspace, "additionalPermissions": map[string]any{"fileSystem": "write"}},
			wantReason: "additional permissions are not allowed",
		},
		{
			name:       "network approval",
			method:     codex.MethodCommandApproval,
			params:     map[string]any{"command": "go test ./...", "cwd": workspace, "networkApprovalContext": map[string]any{"host": "example.com"}},
			wantReason: "network permissions are not allowed",
		},
		{
			name:       "policy amendment",
			method:     codex.MethodCommandApproval,
			params:     map[string]any{"command": "go test ./...", "cwd": workspace, "proposedExecpolicyAmendment": []string{"allow"}},
			wantReason: "approval policy amendments are not allowed",
		},
		{
			name:       "network policy amendment",
			method:     codex.MethodCommandApproval,
			params:     map[string]any{"command": "go test ./...", "cwd": workspace, "proposedNetworkPolicyAmendments": []map[string]any{{"host": "example.com", "action": "allow"}}},
			wantReason: "network permissions are not allowed",
		},
		{
			name:       "single accept unavailable",
			method:     codex.MethodCommandApproval,
			params:     map[string]any{"command": "go test ./...", "cwd": workspace, "availableDecisions": []any{"acceptForSession", "decline"}},
			wantReason: "single-use approval is not available",
		},
		{
			name:       "unknown command approval method",
			method:     "item/command/requestApproval",
			params:     map[string]any{"command": "go test ./...", "cwd": workspace},
			wantReason: "command approval method is not supported",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := &codex.ServerRequest{Method: test.method, Params: rawJSON(t, test.params)}
			allowed, reason := service.approvalAllowed(task, &taskRuntime{}, request)
			if allowed != test.want || reason != test.wantReason {
				t.Fatalf("approvalAllowed() = %t, %q; want %t, %q", allowed, reason, test.want, test.wantReason)
			}
		})
	}
}

func TestFileApprovalRejectsAdditionalPermissionFields(t *testing.T) {
	cfg := testConfig(t)
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace is not configured")
	}
	service := &Service{cfg: cfg}
	task := domain.Task{Workspace: cfg.DefaultWorkspace}
	runtime := &taskRuntime{
		patches:    map[string]string{"item-1": "update inside workspace"},
		patchPaths: map[string][]string{"item-1": {filepath.Join(workspace, "inside.txt")}},
	}
	tests := []struct {
		name       string
		field      string
		value      any
		wantReason string
	}{
		{name: "additional permissions", field: "additionalPermissions", value: map[string]any{"network": true}, wantReason: "additional permissions are not allowed"},
		{name: "network approval", field: "networkApprovalContext", value: map[string]any{"host": "example.com"}, wantReason: "network permissions are not allowed"},
		{name: "unknown permission grant", field: "futurePermissionGrant", value: map[string]any{"scope": "host"}, wantReason: "additional permissions are not allowed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			params := map[string]any{
				"itemId": "item-1", "cwd": workspace, "grantRoot": workspace,
				test.field: test.value,
			}
			request := &codex.ServerRequest{Method: codex.MethodFileApproval, Params: rawJSON(t, params)}
			allowed, reason := service.approvalAllowed(task, runtime, request)
			if allowed || reason != test.wantReason {
				t.Fatalf("approvalAllowed() = %t, %q; want false, %q", allowed, reason, test.wantReason)
			}
		})
	}
}

func TestTextTaskInWorkspaceFileApprovalRemainsAllowed(t *testing.T) {
	cfg := testConfig(t)
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace is not configured")
	}
	service := &Service{cfg: cfg}
	task := domain.Task{Workspace: cfg.DefaultWorkspace}
	runtime := &taskRuntime{
		patches:    map[string]string{"item-1": "update inside workspace"},
		patchPaths: map[string][]string{"item-1": {filepath.Join(workspace, "inside.txt")}},
	}
	request := &codex.ServerRequest{
		Method: codex.MethodFileApproval,
		Params: rawJSON(t, map[string]any{
			"itemId": "item-1", "cwd": workspace, "grantRoot": workspace,
		}),
	}

	allowed, reason := service.approvalAllowed(task, runtime, request)
	if !allowed || reason != "" {
		t.Fatalf("approvalAllowed() = %t, %q; want allowed", allowed, reason)
	}
}

func TestFileChangePatchUpdatedCachesVisiblePatch(t *testing.T) {
	cfg := testConfig(t)
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace is not configured")
	}
	runtime := &taskRuntime{
		taskID:     "task-1",
		patches:    make(map[string]string),
		patchPaths: make(map[string][]string),
	}
	service := &Service{
		cfg:       cfg,
		runtimes:  map[string]*taskRuntime{"task-1": runtime},
		byThread:  map[string]string{"thread-1": "task-1"},
		byTurn:    map[string]string{"turn-1": "task-1"},
		approvals: make(map[string]*approvalRuntime),
		chatLocks: make(map[string]*sync.Mutex),
	}
	path := filepath.Join(workspace, "docs", "plan.md")
	service.handleCodexEvent(codex.Event{
		Kind:   codex.EventNotification,
		Method: "item/fileChange/patchUpdated",
		Params: rawJSON(t, map[string]any{
			"threadId": "thread-1",
			"turnId":   "turn-1",
			"itemId":   "item-1",
			"changes": []any{
				map[string]any{
					"path": path,
					"diff": "@@ -0,0 +1 @@\n+# Plan\n",
					"kind": map[string]any{"type": "add"},
				},
			},
		}),
	})

	runtime.mu.Lock()
	patch := runtime.patches["item-1"]
	paths := append([]string(nil), runtime.patchPaths["item-1"]...)
	runtime.mu.Unlock()
	if !strings.Contains(patch, "# Plan") || !strings.Contains(patch, path) {
		t.Fatalf("cached patch = %q; want visible diff and path", patch)
	}
	if len(paths) != 1 || paths[0] != path {
		t.Fatalf("cached paths = %#v; want [%q]", paths, path)
	}

	task := domain.Task{Workspace: cfg.DefaultWorkspace}
	request := &codex.ServerRequest{
		Method: codex.MethodFileApproval,
		Params: rawJSON(t, map[string]any{
			"threadId": "thread-1", "turnId": "turn-1", "itemId": "item-1",
		}),
	}
	allowed, reason := service.approvalAllowed(task, runtime, request)
	if !allowed || reason != "" {
		t.Fatalf("approvalAllowed() = %t, %q; want allowed", allowed, reason)
	}
}

func TestFileChangeItemStartedCachesApprovalPatch(t *testing.T) {
	cfg := testConfig(t)
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace is not configured")
	}
	runtime := &taskRuntime{
		taskID:     "task-1",
		patches:    make(map[string]string),
		patchPaths: make(map[string][]string),
	}
	service := &Service{
		cfg:       cfg,
		runtimes:  map[string]*taskRuntime{"task-1": runtime},
		byThread:  map[string]string{"thread-1": "task-1"},
		byTurn:    map[string]string{"turn-1": "task-1"},
		approvals: make(map[string]*approvalRuntime),
		chatLocks: make(map[string]*sync.Mutex),
	}
	path := filepath.Join(workspace, "README.md")
	service.handleCodexEvent(codex.Event{
		Kind:   codex.EventNotification,
		Method: "item/started",
		Params: rawJSON(t, map[string]any{
			"threadId": "thread-1",
			"turnId":   "turn-1",
			"item": map[string]any{
				"id":   "item-1",
				"type": "fileChange",
				"changes": []any{map[string]any{
					"path": path,
					"diff": "@@ -1 +1 @@\n-old\n+new",
					"kind": map[string]any{"type": "update"},
				}},
			},
		}),
	})

	request := &codex.ServerRequest{
		Method: codex.MethodFileApproval,
		Params: rawJSON(t, map[string]any{"itemId": "item-1"}),
	}
	allowed, reason := service.approvalAllowed(domain.Task{Workspace: cfg.DefaultWorkspace}, runtime, request)
	if !allowed || reason != "" {
		t.Fatalf("approvalAllowed() = %t, %q; want allowed", allowed, reason)
	}
}

func TestFileChangePatchUpdatedAcceptsStringKind(t *testing.T) {
	cfg := testConfig(t)
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace is not configured")
	}
	runtime := &taskRuntime{
		taskID:     "task-1",
		patches:    make(map[string]string),
		patchPaths: make(map[string][]string),
	}
	service := &Service{
		cfg:       cfg,
		runtimes:  map[string]*taskRuntime{"task-1": runtime},
		byThread:  map[string]string{"thread-1": "task-1"},
		byTurn:    map[string]string{"turn-1": "task-1"},
		approvals: make(map[string]*approvalRuntime),
		chatLocks: make(map[string]*sync.Mutex),
	}
	path := filepath.Join(workspace, "README.md")
	service.handleCodexEvent(codex.Event{
		Kind:   codex.EventNotification,
		Method: "item/fileChange/patchUpdated",
		Params: rawJSON(t, map[string]any{
			"threadId": "thread-1",
			"turnId":   "turn-1",
			"itemId":   "item-1",
			"changes": []any{map[string]any{
				"path": path,
				"diff": "@@ -1 +1 @@\n-old\n+new",
				"kind": "update",
			}},
		}),
	})

	request := &codex.ServerRequest{
		Method: codex.MethodFileApproval,
		Params: rawJSON(t, map[string]any{"itemId": "item-1"}),
	}
	allowed, reason := service.approvalAllowed(domain.Task{Workspace: cfg.DefaultWorkspace}, runtime, request)
	if !allowed || reason != "" {
		t.Fatalf("approvalAllowed() = %t, %q; want allowed", allowed, reason)
	}
	if detail := service.approvalDetail(runtime, request.Params); !strings.Contains(detail, "README.md") || !strings.Contains(detail, "+new") {
		t.Fatalf("approvalDetail() = %q; want visible string-kind patch", detail)
	}
}

func TestFileChangePatchUpdatedCachesRawPatch(t *testing.T) {
	cfg := testConfig(t)
	if _, ok := cfg.Workspace(cfg.DefaultWorkspace); !ok {
		t.Fatal("default workspace is not configured")
	}
	runtime := &taskRuntime{
		taskID:     "task-1",
		patches:    make(map[string]string),
		patchPaths: make(map[string][]string),
	}
	service := &Service{
		cfg:       cfg,
		runtimes:  map[string]*taskRuntime{"task-1": runtime},
		byThread:  map[string]string{"thread-1": "task-1"},
		byTurn:    map[string]string{"turn-1": "task-1"},
		approvals: make(map[string]*approvalRuntime),
		chatLocks: make(map[string]*sync.Mutex),
	}
	patch := "*** Begin Patch\n*** Add File: docs/plan.md\n+# Plan\n*** End Patch"
	service.handleCodexEvent(codex.Event{
		Kind:   codex.EventNotification,
		Method: "item/fileChange/patchUpdated",
		Params: rawJSON(t, map[string]any{
			"threadId": "thread-1",
			"turnId":   "turn-1",
			"itemId":   "item-1",
			"patch":    patch,
		}),
	})

	runtime.mu.Lock()
	cached := runtime.patches["item-1"]
	paths := append([]string(nil), runtime.patchPaths["item-1"]...)
	runtime.mu.Unlock()
	if !strings.Contains(cached, "# Plan") {
		t.Fatalf("cached patch = %q; want raw patch content", cached)
	}
	if len(paths) != 1 || paths[0] != "docs/plan.md" {
		t.Fatalf("cached paths = %#v; want [docs/plan.md]", paths)
	}

	request := &codex.ServerRequest{
		Method: codex.MethodFileApproval,
		Params: rawJSON(t, map[string]any{"itemId": "item-1"}),
	}
	allowed, reason := service.approvalAllowed(domain.Task{Workspace: cfg.DefaultWorkspace}, runtime, request)
	if !allowed || reason != "" {
		t.Fatalf("approvalAllowed() = %t, %q; want allowed", allowed, reason)
	}
}

func TestFileApprovalWaitsForLatePatchNotification(t *testing.T) {
	cfg := testConfig(t)
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace is not configured")
	}
	runtime := &taskRuntime{
		patches:    make(map[string]string),
		patchPaths: make(map[string][]string),
	}
	service := &Service{ctx: context.Background(), cfg: cfg}
	task := domain.Task{Workspace: cfg.DefaultWorkspace}
	request := &codex.ServerRequest{
		Method: codex.MethodFileApproval,
		Params: rawJSON(t, map[string]any{
			"itemId": "late-item", "grantRoot": workspace,
		}),
	}
	patchStored := make(chan struct{})
	go func() {
		time.Sleep(25 * time.Millisecond)
		runtime.mu.Lock()
		runtime.patches["late-item"] = "add: late.go\n+package bridge"
		runtime.patchPaths["late-item"] = []string{filepath.Join(workspace, "late.go")}
		runtime.mu.Unlock()
		close(patchStored)
	}()

	allowed, reason := service.waitForFileApprovalPatch(task, runtime, request)
	<-patchStored
	if !allowed || reason != "" {
		t.Fatalf("waitForFileApprovalPatch() = %t, %q; want allowed", allowed, reason)
	}
}

func TestLegacyApplyPatchApprovalInsideWorkspaceIsAllowed(t *testing.T) {
	cfg := testConfig(t)
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace is not configured")
	}
	service := &Service{cfg: cfg}
	task := domain.Task{Workspace: cfg.DefaultWorkspace}
	request := &codex.ServerRequest{
		Method: codex.MethodLegacyFileApproval,
		Params: rawJSON(t, map[string]any{
			"callId": "call-1",
			"fileChanges": map[string]any{
				filepath.Join(workspace, "docs", "plan.md"): map[string]any{
					"type": "add", "content": "# Plan\n",
				},
			},
		}),
	}

	allowed, reason := service.approvalAllowed(task, &taskRuntime{}, request)
	if !allowed || reason != "" {
		t.Fatalf("approvalAllowed() = %t, %q; want allowed", allowed, reason)
	}
	if detail := service.approvalDetail(&taskRuntime{}, request.Params); !strings.Contains(detail, "docs") || !strings.Contains(detail, "# Plan") {
		t.Fatalf("approvalDetail() = %q; want visible legacy patch", detail)
	}
}

func TestLegacyApplyPatchApprovalOutsideWorkspaceIsRejected(t *testing.T) {
	cfg := testConfig(t)
	service := &Service{cfg: cfg}
	task := domain.Task{Workspace: cfg.DefaultWorkspace}
	request := &codex.ServerRequest{
		Method: codex.MethodLegacyFileApproval,
		Params: rawJSON(t, map[string]any{
			"callId": "call-1",
			"fileChanges": map[string]any{
				filepath.Join(t.TempDir(), "outside.md"): map[string]any{
					"type": "add", "content": "outside",
				},
			},
		}),
	}

	allowed, reason := service.approvalAllowed(task, &taskRuntime{}, request)
	if allowed || reason != "patch path is outside the configured workspace" {
		t.Fatalf("approvalAllowed() = %t, %q; want outside-workspace rejection", allowed, reason)
	}
}

func TestServiceRecoverRemovesStaleTemporaryImages(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	directory := filepath.Join(cfg.DataDir, "tmp-images")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(directory, "stale.png")
	if err := os.WriteFile(stale, testPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(context.Background(), cfg, state, newFakeCodex(), &fakeMessenger{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale temporary image still exists: %v", err)
	}
}

func TestServiceRunCleanupPreventsLateImageRecreation(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	client := newFakeCodex()
	messenger := &blockingImageMessenger{
		fakeMessenger: &fakeMessenger{imageData: testPNG(t)},
		started:       make(chan struct{}),
		release:       make(chan struct{}),
	}
	serviceCtx, serviceCancel := context.WithCancel(context.Background())
	defer serviceCancel()
	service, err := NewService(serviceCtx, cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	runCtx, stopRun := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- service.Run(runCtx) }()

	if err := service.HandleMessage(serviceCtx, Message{
		EventID: "late-image", MessageID: "late-image-message", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", MessageType: "image", ImageKey: "img_late",
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-messenger.started:
	case <-time.After(2 * time.Second):
		t.Fatal("image download did not start")
	}
	directory := service.imageTempDir()
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(directory, "stale.png")
	if err := os.WriteFile(marker, testPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}

	stopRun()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Service.Run() waited for the blocked download")
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary image directory remained after Run exit: %v", err)
	}
	service.mu.Lock()
	stopping := service.stopping
	service.mu.Unlock()
	if !stopping {
		t.Fatal("service did not enter stopping state")
	}

	close(messenger.release)
	waitFor(t, func() bool {
		task, ok := state.GetTask(stableID("task", "late-image"))
		return ok && task.Status == domain.TaskFailed
	})
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("late image download recreated temporary directory: %v", err)
	}
	if _, err := service.prepareImage(context.Background(), "message", "img_after_stop"); err == nil || !strings.Contains(err.Error(), "bridge is stopping") {
		t.Fatalf("prepareImage() after stop error = %v", err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("post-stop image preparation recreated temporary directory: %v", err)
	}
}

func TestServiceRejectsUnauthorizedSender(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	client := newFakeCodex()
	messenger := &fakeMessenger{}
	service, err := NewService(context.Background(), cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	err = service.HandleMessage(context.Background(), Message{
		EventID: "unauthorized-event", MessageID: "message-2", ChatID: "chat-1",
		SenderOpenID: "ou_denied", ChatType: "p2p", Text: "run a command",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(state.ListTasks()) != 0 || messenger.sentCount() != 0 {
		t.Fatal("unauthorized sender triggered a task")
	}
}

type fakeCodex struct {
	mu            sync.Mutex
	events        chan codex.Event
	lastThread    codex.ThreadStartParams
	lastResume    codex.ThreadResumeParams
	lastTurn      codex.TurnStartParams
	threadStarts  int
	threadResumes int
	turnStarts    int
}

func newFakeCodex() *fakeCodex {
	return &fakeCodex{events: make(chan codex.Event, 16)}
}

func (f *fakeCodex) Events() <-chan codex.Event { return f.events }

func (f *fakeCodex) ThreadStart(_ context.Context, params codex.ThreadStartParams) (codex.Thread, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastThread = params
	f.threadStarts++
	return codex.Thread{ID: fmt.Sprintf("thread-%d", f.threadStarts)}, nil
}

func (f *fakeCodex) ThreadResume(_ context.Context, params codex.ThreadResumeParams) (codex.Thread, error) {
	f.mu.Lock()
	f.lastResume = params
	f.threadResumes++
	f.mu.Unlock()
	return codex.Thread{ID: params.ThreadID}, nil
}

func (f *fakeCodex) TurnStart(_ context.Context, params codex.TurnStartParams) (codex.Turn, error) {
	f.mu.Lock()
	f.lastTurn = params
	f.turnStarts++
	turnID := fmt.Sprintf("turn-%d", f.turnStarts)
	f.mu.Unlock()
	return codex.Turn{ID: turnID}, nil
}

func (f *fakeCodex) turnParams() codex.TurnStartParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastTurn
}

func (f *fakeCodex) threadStartParams() codex.ThreadStartParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastThread
}

func (f *fakeCodex) threadResumeParams() codex.ThreadResumeParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastResume
}

func (f *fakeCodex) InterruptTurn(context.Context, string, string) error { return nil }

func (f *fakeCodex) threadCallCounts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.threadStarts, f.threadResumes
}

type fakeMessenger struct {
	mu                       sync.Mutex
	replies                  []string
	texts                    []string
	sent                     []domain.TaskView
	resumes                  []domain.ResumeView
	taskLists                []domain.TaskListView
	taskListUpdates          []domain.TaskListView
	taskListUpdateMessageIDs []string
	updates                  []domain.TaskView
	imageData                []byte
	downloadErr              error
	downloads                int
}

type blockingImageMessenger struct {
	*fakeMessenger
	started   chan struct{}
	release   chan struct{}
	startOnce sync.Once
}

func (f *blockingImageMessenger) DownloadImage(ctx context.Context, messageID, imageKey string, maxBytes int64) ([]byte, error) {
	f.startOnce.Do(func() { close(f.started) })
	<-f.release
	return f.fakeMessenger.DownloadImage(ctx, messageID, imageKey, maxBytes)
}

func (f *fakeMessenger) ReplyText(_ context.Context, _ string, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, text)
	return nil
}

func (f *fakeMessenger) SendText(_ context.Context, _, _, text string) error {
	f.mu.Lock()
	f.texts = append(f.texts, text)
	f.mu.Unlock()
	return nil
}

func (f *fakeMessenger) SendTaskCard(_ context.Context, _ string, view domain.TaskView) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, view)
	return "card-1", nil
}

func (f *fakeMessenger) SendResumeCard(_ context.Context, _ string, view domain.ResumeView) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resumes = append(f.resumes, view)
	return "resume-card-1", nil
}

func (f *fakeMessenger) SendTaskListCard(_ context.Context, _ string, view domain.TaskListView) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.taskLists = append(f.taskLists, view)
	return "task-list-card-1", nil
}

func (f *fakeMessenger) UpdateTaskCard(_ context.Context, _ string, view domain.TaskView) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates = append(f.updates, view)
	return nil
}

func (f *fakeMessenger) UpdateTaskListCard(_ context.Context, messageID string, view domain.TaskListView) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.taskListUpdateMessageIDs = append(f.taskListUpdateMessageIDs, messageID)
	f.taskListUpdates = append(f.taskListUpdates, view)
	return nil
}

func (f *fakeMessenger) DownloadImage(_ context.Context, _, _ string, _ int64) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.downloads++
	if f.downloadErr != nil {
		return nil, f.downloadErr
	}
	return append([]byte(nil), f.imageData...), nil
}

func (f *fakeMessenger) downloadCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.downloads
}

func (f *fakeMessenger) lastUpdate() domain.TaskView {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.updates) == 0 {
		return domain.TaskView{}
	}
	return f.updates[len(f.updates)-1]
}

func (f *fakeMessenger) sentCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func (f *fakeMessenger) updateCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.updates)
}

func (f *fakeMessenger) lastResume() domain.ResumeView {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.resumes) == 0 {
		return domain.ResumeView{}
	}
	return f.resumes[len(f.resumes)-1]
}

func TestServiceRuntimeForLegacyApprovalConversationID(t *testing.T) {
	runtime := &taskRuntime{taskID: "task-legacy-approval"}
	service := &Service{
		runtimes: map[string]*taskRuntime{
			runtime.taskID: runtime,
		},
		byThread: map[string]string{
			"conversation-legacy": runtime.taskID,
		},
		byTurn: make(map[string]string),
	}

	got := service.runtimeForParams([]byte(`{"conversationId":"conversation-legacy","callId":"call-1"}`))
	if got != runtime {
		t.Fatalf("runtimeForParams() = %p, want %p", got, runtime)
	}
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	workspace := t.TempDir()
	configDir := t.TempDir()
	path := filepath.Join(configDir, "config.json")
	content := `{
  "default_workspace":"main",
  "workspaces":{"main":` + jsonString(workspace) + `},
  "allowed_open_ids":["ou_allowed"],
  "task_timeout":"2m",
  "approval_timeout":"1m",
  "max_concurrent_tasks":1
}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func jsonString(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func sandboxPolicyType(value any) string {
	policy, _ := value.(map[string]any)
	result, _ := policy["type"].(string)
	return result
}

func testPNG(t *testing.T) []byte {
	t.Helper()
	value := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			value.Set(x, y, color.RGBA{R: 255, A: 255})
		}
	}
	var output bytes.Buffer
	if err := png.Encode(&output, value); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func testPNGHeader(width, height int) []byte {
	var output bytes.Buffer
	output.Write([]byte("\x89PNG\r\n\x1a\n"))
	var data [13]byte
	binary.BigEndian.PutUint32(data[0:4], uint32(width))
	binary.BigEndian.PutUint32(data[4:8], uint32(height))
	data[8] = 8
	data[9] = 2
	var encoded [4]byte
	binary.BigEndian.PutUint32(encoded[:], uint32(len(data)))
	output.Write(encoded[:])
	output.WriteString("IHDR")
	output.Write(data[:])
	checksum := crc32.NewIEEE()
	_, _ = checksum.Write([]byte("IHDR"))
	_, _ = checksum.Write(data[:])
	binary.BigEndian.PutUint32(encoded[:], checksum.Sum32())
	output.Write(encoded[:])
	return output.Bytes()
}

func testJPEG(t *testing.T) []byte {
	t.Helper()
	value := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			value.Set(x, y, color.RGBA{B: 255, A: 255})
		}
	}
	var output bytes.Buffer
	if err := jpeg.Encode(&output, value, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func rawJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition was not met before timeout")
}
