package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

func TestStoreRoundTrip(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	s, err := Open(dir, Options{MaxEventIDs: 2})
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	now := time.Now().UTC().Truncate(time.Second)
	session := domain.Session{
		ChatID:          "oc_chat_1",
		RequesterOpenID: "ou_user_1",
		Workspace:       "auto-toolkit",
		ThreadID:        "thread_1",
		ThreadControls: map[string]domain.ThreadControlState{
			"thread_1": domain.ThreadControlManaged,
			"thread_0": domain.ThreadControlReleased,
		},
		ActiveTaskID: "task_1",
		UpdatedAt:    now,
	}
	if err := s.SaveSession(session); err != nil {
		t.Fatalf("SaveSession() error = %v", err)
	}

	task := domain.Task{
		ID:              "task_1",
		ChatID:          "oc_chat_1",
		RequesterOpenID: "ou_user_1",
		Workspace:       "auto-toolkit",
		Prompt:          "run tests",
		ThreadID:        "thread_1",
		CardMessageID:   "om_card_1",
		Status:          domain.TaskRunning,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := s.SaveTask(task); err != nil {
		t.Fatalf("SaveTask() error = %v", err)
	}

	duplicate, err := s.CheckAndRecordEvent("event_1")
	if err != nil || duplicate {
		t.Fatalf("first CheckAndRecordEvent() = (%v, %v), want (false, nil)", duplicate, err)
	}
	duplicate, err = s.CheckAndRecordEvent("event_1")
	if err != nil || !duplicate {
		t.Fatalf("second CheckAndRecordEvent() = (%v, %v), want (true, nil)", duplicate, err)
	}
	if _, err := s.CheckAndRecordEvent("event_2"); err != nil {
		t.Fatalf("record event_2: %v", err)
	}
	if _, err := s.CheckAndRecordEvent("event_3"); err != nil {
		t.Fatalf("record event_3: %v", err)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	reopened, err := Open(dir, Options{MaxEventIDs: 2})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	gotSession, ok := reopened.GetSession(session.ChatID, session.RequesterOpenID)
	if !ok || !reflect.DeepEqual(gotSession, session) {
		t.Fatalf("GetSession() = (%+v, %v), want (%+v, true)", gotSession, ok, session)
	}
	gotTask, ok := reopened.GetTask(task.ID)
	if !ok || gotTask != task {
		t.Fatalf("GetTask() = (%+v, %v), want (%+v, true)", gotTask, ok, task)
	}
	duplicate, err = reopened.CheckAndRecordEvent("event_2")
	if err != nil || !duplicate {
		t.Fatalf("retained event duplicate = (%v, %v), want (true, nil)", duplicate, err)
	}
	duplicate, err = reopened.CheckAndRecordEvent("event_1")
	if err != nil || duplicate {
		t.Fatalf("evicted event duplicate = (%v, %v), want (false, nil)", duplicate, err)
	}

	if _, err := os.Stat(s.Path()); err != nil {
		t.Fatalf("state file missing: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(s.Path())
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got&0o077 != 0 {
			t.Fatalf("state file mode = %o, want no group/other permissions", got)
		}
	}
}

func TestStoreUpdateAndConcurrentAccess(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	const count = 24
	var wg sync.WaitGroup
	errs := make(chan error, count)
	for i := 0; i < count; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			chatID := "chat_" + string(rune('a'+i))
			err := s.UpdateSession(chatID, "ou_user", func(session *domain.Session) error {
				session.Workspace = "workspace"
				session.ThreadID = "thread_" + chatID
				return nil
			})
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("UpdateSession() error = %v", err)
	}

	for i := 0; i < count; i++ {
		chatID := "chat_" + string(rune('a'+i))
		session, ok := s.GetSession(chatID, "ou_user")
		if !ok || session.ThreadID != "thread_"+chatID {
			t.Fatalf("GetSession(%q) = (%+v, %v)", chatID, session, ok)
		}
	}
}

func TestStoreUpdateTask(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.UpdateTask("task_1", func(task *domain.Task) error {
		task.ChatID = "chat_1"
		task.Status = domain.TaskQueued
		return nil
	}); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if err := s.UpdateTask("task_1", func(task *domain.Task) error {
		task.Status = domain.TaskWaitingApproval
		task.CardMessageID = "message_1"
		return nil
	}); err != nil {
		t.Fatalf("update task: %v", err)
	}

	task, ok := s.GetTask("task_1")
	if !ok || task.Status != domain.TaskWaitingApproval || task.CardMessageID != "message_1" {
		t.Fatalf("GetTask() = (%+v, %v)", task, ok)
	}
}

func TestOpenRejectsCorruptState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		data string
	}{
		{name: "invalid JSON", data: `{"version":`},
		{name: "unknown field", data: `{"version":1,"sessions":{},"tasks":{},"event_ids":[],"extra":true}`},
		{name: "invalid session key", data: `{"version":1,"sessions":{"chat_a":{"chat_id":"chat_b","workspace":"workspace","updated_at":"0001-01-01T00:00:00Z"}},"tasks":{},"event_ids":[]}`},
		{name: "trailing JSON", data: `{"version":1,"sessions":{},"tasks":{},"event_ids":[]} {}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, stateFileName)
			if err := os.WriteFile(path, []byte(tt.data), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Open(dir, Options{})
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Open() error = %v, want ErrCorrupt", err)
			}
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("Open() error = %v, want state path", err)
			}
		})
	}
}

func TestFailedWriteDoesNotCommitMemoryState(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.path = filepath.Join(dir, "missing", stateFileName)

	session := domain.Session{ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "workspace"}
	if err := s.SaveSession(session); err == nil {
		t.Fatal("SaveSession() error = nil, want write error")
	}
	if _, ok := s.GetSession(session.ChatID, session.RequesterOpenID); ok {
		t.Fatal("failed SaveSession() changed in-memory state")
	}

	duplicate, err := s.CheckAndRecordEvent("event_1")
	if err == nil || duplicate {
		t.Fatalf("CheckAndRecordEvent() = (%v, %v), want (false, error)", duplicate, err)
	}
	s.path = filepath.Join(dir, stateFileName)
	duplicate, err = s.CheckAndRecordEvent("event_1")
	if err != nil || duplicate {
		t.Fatalf("retry CheckAndRecordEvent() = (%v, %v), want (false, nil)", duplicate, err)
	}
	if _, started, err := s.BeginEvent("event_2"); err != nil || !started {
		t.Fatalf("BeginEvent() = started %v, error %v", started, err)
	}
	s.path = filepath.Join(dir, "missing", stateFileName)
	if err := s.CompleteEvent("event_2"); err == nil {
		t.Fatal("CompleteEvent() error = nil, want write error")
	}
	if state, ok := s.GetEventState("event_2"); !ok || state != EventProcessing {
		t.Fatalf("failed completion state = (%q, %v)", state, ok)
	}
	s.path = filepath.Join(dir, stateFileName)
	if err := s.AbortEvent("event_2"); err != nil {
		t.Fatalf("AbortEvent() after completion failure = %v", err)
	}
	if _, started, err := s.BeginEvent("event_2"); err != nil || !started {
		t.Fatalf("retry BeginEvent() = started %v, error %v", started, err)
	}
}

func TestStoreRejectsInvalidValues(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.SaveSession(domain.Session{ChatID: "chat_1", RequesterOpenID: "ou_user"}); err == nil {
		t.Fatal("SaveSession() accepted an empty workspace")
	}
	if err := s.SaveTask(domain.Task{ID: "task_1", ChatID: "chat_1", Status: "unknown"}); err == nil {
		t.Fatal("SaveTask() accepted an invalid status")
	}
	if _, err := s.CheckAndRecordEvent("  "); err == nil {
		t.Fatal("CheckAndRecordEvent() accepted an empty event ID")
	}
}

func TestClaimTaskAllowsOnlyOneConcurrentTaskPerChat(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	expected := domain.Session{ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "workspace", ThreadID: "thread_1", UpdatedAt: now}
	if err := s.SaveSession(expected); err != nil {
		t.Fatal(err)
	}
	tasks := []domain.Task{
		{ID: "task_1", ChatID: expected.ChatID, RequesterOpenID: expected.RequesterOpenID, Workspace: expected.Workspace, ThreadID: expected.ThreadID, Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now},
		{ID: "task_2", ChatID: expected.ChatID, RequesterOpenID: expected.RequesterOpenID, Workspace: expected.Workspace, ThreadID: expected.ThreadID, Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now},
	}

	start := make(chan struct{})
	results := make(chan error, len(tasks))
	for _, task := range tasks {
		task := task
		go func() {
			<-start
			results <- s.ClaimTask(task, expected)
		}()
	}
	close(start)
	var succeeded, busy int
	for range tasks {
		err := <-results
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrSessionBusy):
			busy++
		default:
			t.Fatalf("ClaimTask() unexpected error = %v", err)
		}
	}
	if succeeded != 1 || busy != 1 {
		t.Fatalf("ClaimTask() results: succeeded=%d busy=%d", succeeded, busy)
	}
	session, ok := s.GetSession(expected.ChatID, expected.RequesterOpenID)
	if !ok || session.ActiveTaskID == "" {
		t.Fatalf("claimed session = (%+v, %v)", session, ok)
	}
	if _, ok := s.GetTask(session.ActiveTaskID); !ok {
		t.Fatalf("active task %q was not saved", session.ActiveTaskID)
	}
	if got := len(s.ListTasks()); got != 1 {
		t.Fatalf("saved tasks = %d, want 1", got)
	}
}

func TestClaimTaskAllowsDifferentThreadsForSameSession(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	session := domain.Session{
		ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "workspace", ThreadID: "thread_a", UpdatedAt: now,
	}
	if err := s.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	taskA := domain.Task{
		ID: "task_a", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, ThreadID: session.ThreadID, Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.ClaimTask(taskA, session); err != nil {
		t.Fatal(err)
	}

	selectedB, err := s.SelectSessionThread(
		session.ChatID, session.RequesterOpenID, session.Workspace, "thread_b", "", now.Add(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	if selectedB.ActiveTaskID != "" || selectedB.ThreadID != "thread_b" {
		t.Fatalf("selected thread B session = %+v", selectedB)
	}
	taskB := domain.Task{
		ID: "task_b", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, ThreadID: "thread_b", Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.ClaimTask(taskB, selectedB); err != nil {
		t.Fatalf("ClaimTask(thread B) error = %v", err)
	}

	current, ok := s.GetSession(session.ChatID, session.RequesterOpenID)
	if !ok || current.ThreadID != taskB.ThreadID || current.ActiveTaskID != taskB.ID {
		t.Fatalf("session after thread B claim = %+v, ok=%v", current, ok)
	}
	if got := len(s.ListTasks()); got != 2 {
		t.Fatalf("saved tasks = %d, want 2", got)
	}
	selectedA, err := s.SelectSessionThread(
		session.ChatID, session.RequesterOpenID, session.Workspace, taskA.ThreadID, "", now.Add(2*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	if selectedA.ThreadID != taskA.ThreadID || selectedA.ActiveTaskID != taskA.ID {
		t.Fatalf("reselected thread A session = %+v", selectedA)
	}
}

func TestClaimTaskRejectsActiveThreadOwnedByAnotherSession(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	firstSession := domain.Session{
		ChatID: "chat_1", RequesterOpenID: "ou_first", Workspace: "workspace", ThreadID: "thread_shared", UpdatedAt: now,
	}
	secondSession := domain.Session{
		ChatID: "chat_2", RequesterOpenID: "ou_second", Workspace: "workspace", ThreadID: "thread_shared", UpdatedAt: now,
	}
	if err := s.SaveSession(firstSession); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSession(secondSession); err != nil {
		t.Fatal(err)
	}
	firstTask := domain.Task{
		ID: "task_first", ChatID: firstSession.ChatID, RequesterOpenID: firstSession.RequesterOpenID,
		Workspace: firstSession.Workspace, ThreadID: firstSession.ThreadID, Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.ClaimTask(firstTask, firstSession); err != nil {
		t.Fatal(err)
	}
	secondTask := domain.Task{
		ID: "task_second", ChatID: secondSession.ChatID, RequesterOpenID: secondSession.RequesterOpenID,
		Workspace: secondSession.Workspace, ThreadID: secondSession.ThreadID, Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.ClaimTask(secondTask, secondSession); !errors.Is(err, ErrThreadBusy) {
		t.Fatalf("ClaimTask(shared thread) error = %v, want ErrThreadBusy", err)
	}
	if _, ok := s.GetTask(secondTask.ID); ok {
		t.Fatal("conflicting task was persisted")
	}
}

func TestClaimTaskRejectsChangedSession(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	expected := domain.Session{ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "old"}
	if err := s.SaveSession(domain.Session{ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "new"}); err != nil {
		t.Fatal(err)
	}
	task := domain.Task{ID: "task_1", ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "old", Status: domain.TaskQueued}
	if err := s.ClaimTask(task, expected); !errors.Is(err, ErrSessionChanged) {
		t.Fatalf("ClaimTask() error = %v, want ErrSessionChanged", err)
	}
	if _, ok := s.GetTask(task.ID); ok {
		t.Fatal("failed claim saved the task")
	}
}

func TestFinalizeTaskUpdatesTaskAndClearsMatchingSession(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	session := domain.Session{ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "workspace", UpdatedAt: now}
	task := domain.Task{ID: "task_1", ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "workspace", Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now}
	if err := s.ClaimTask(task, session); err != nil {
		t.Fatal(err)
	}
	finishedAt := now.Add(time.Minute)
	if err := s.FinalizeTask(task.ID, task.ChatID, func(current *domain.Task) error {
		current.Status = domain.TaskCompleted
		current.Summary = "done"
		current.UpdatedAt = finishedAt
		return nil
	}); err != nil {
		t.Fatalf("FinalizeTask() error = %v", err)
	}
	gotTask, ok := s.GetTask(task.ID)
	if !ok || gotTask.Status != domain.TaskCompleted || gotTask.Summary != "done" {
		t.Fatalf("final task = (%+v, %v)", gotTask, ok)
	}
	gotSession, ok := s.GetSession(task.ChatID, task.RequesterOpenID)
	if !ok || gotSession.ActiveTaskID != "" || !gotSession.UpdatedAt.Equal(finishedAt) {
		t.Fatalf("final session = (%+v, %v)", gotSession, ok)
	}
}

func TestFinalizeBackgroundTaskDoesNotClearSelectedTask(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	session := domain.Session{
		ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "workspace", ThreadID: "thread_a", UpdatedAt: now,
	}
	if err := s.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	taskA := domain.Task{
		ID: "task_a", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, ThreadID: session.ThreadID, Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.ClaimTask(taskA, session); err != nil {
		t.Fatal(err)
	}
	selectedB, err := s.SelectSessionThread(
		session.ChatID, session.RequesterOpenID, session.Workspace, "thread_b", "", now.Add(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	taskB := domain.Task{
		ID: "task_b", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, ThreadID: "thread_b", Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.ClaimTask(taskB, selectedB); err != nil {
		t.Fatal(err)
	}
	if err := s.FinalizeTask(taskA.ID, taskA.ChatID, func(current *domain.Task) error {
		current.Status = domain.TaskCompleted
		current.UpdatedAt = now.Add(2 * time.Second)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	current, ok := s.GetSession(session.ChatID, session.RequesterOpenID)
	if !ok || current.ThreadID != taskB.ThreadID || current.ActiveTaskID != taskB.ID {
		t.Fatalf("selected task B was cleared by task A finalization: %+v, ok=%v", current, ok)
	}
}

func TestSelectEmptyThreadAllowsIndependentProvisionalTasks(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	session := domain.Session{ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "workspace", UpdatedAt: now}
	if err := s.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	taskA := domain.Task{
		ID: "task_a", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.ClaimTask(taskA, session); err != nil {
		t.Fatal(err)
	}

	fresh, err := s.SelectSessionThread(
		session.ChatID, session.RequesterOpenID, session.Workspace, "", "", now.Add(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.ActiveTaskID != "" {
		t.Fatalf("fresh empty-thread selection attached provisional task %q", fresh.ActiveTaskID)
	}
	taskB := domain.Task{
		ID: "task_b", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.ClaimTask(taskB, fresh); err != nil {
		t.Fatalf("ClaimTask(second provisional task) error = %v", err)
	}
	if _, selected, err := s.BindTaskThread(taskA.ID, "thread_a", domain.ThreadControlManaged, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	} else if selected.ThreadID != "" || selected.ActiveTaskID != taskB.ID {
		t.Fatalf("late task A bind moved current selection: %+v", selected)
	}
	if _, selected, err := s.BindTaskThread(taskB.ID, "thread_b", domain.ThreadControlManaged, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	} else if selected.ThreadID != "thread_b" || selected.ActiveTaskID != taskB.ID {
		t.Fatalf("selected task B bind did not advance selection: %+v", selected)
	}
}

func TestBindTaskThreadRejectsAnotherActiveTask(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	session := domain.Session{ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "workspace", UpdatedAt: now}
	if err := s.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	taskA := domain.Task{ID: "task_a", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID, Workspace: session.Workspace, Status: domain.TaskQueued}
	if err := s.ClaimTask(taskA, session); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.SelectSessionThread(session.ChatID, session.RequesterOpenID, session.Workspace, "", "", now)
	if err != nil {
		t.Fatal(err)
	}
	taskB := domain.Task{ID: "task_b", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID, Workspace: session.Workspace, Status: domain.TaskQueued}
	if err := s.ClaimTask(taskB, fresh); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BindTaskThread(taskA.ID, "thread_shared", "", now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BindTaskThread(taskB.ID, "thread_shared", "", now); !errors.Is(err, ErrThreadBusy) {
		t.Fatalf("BindTaskThread(shared thread) error = %v, want ErrThreadBusy", err)
	}
	if current, _ := s.GetTask(taskB.ID); current.ThreadID != "" {
		t.Fatalf("conflicting task B thread = %q, want empty", current.ThreadID)
	}
}

func TestBindTaskThreadAttachesThreadSelectedBeforeBind(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	session := domain.Session{ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "workspace", UpdatedAt: now}
	if err := s.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	task := domain.Task{
		ID: "task_a", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.ClaimTask(task, session); err != nil {
		t.Fatal(err)
	}
	selected, err := s.SelectSessionThread(
		session.ChatID, session.RequesterOpenID, session.Workspace, "thread_a", "", now.Add(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	if selected.ActiveTaskID != "" {
		t.Fatalf("pre-bind selection active task = %q, want empty", selected.ActiveTaskID)
	}

	bound, selected, err := s.BindTaskThread(task.ID, "thread_a", domain.ThreadControlManaged, now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if bound.ThreadID != "thread_a" {
		t.Fatalf("bound task thread = %q", bound.ThreadID)
	}
	if selected.ThreadID != "thread_a" || selected.ActiveTaskID != task.ID {
		t.Fatalf("already-selected thread was not attached to task: %+v", selected)
	}
}

func TestBindProvisionalTaskLosesToTaskClaimedOnSelectedThread(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	session := domain.Session{ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "workspace", UpdatedAt: now}
	if err := s.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	provisional := domain.Task{
		ID: "task_provisional", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.ClaimTask(provisional, session); err != nil {
		t.Fatal(err)
	}
	selected, err := s.SelectSessionThread(
		session.ChatID, session.RequesterOpenID, session.Workspace, "thread_visible", "", now.Add(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	claimed := domain.Task{
		ID: "task_claimed", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, ThreadID: "thread_visible", Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.ClaimTask(claimed, selected); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BindTaskThread(provisional.ID, claimed.ThreadID, "", now.Add(2*time.Second)); !errors.Is(err, ErrThreadBusy) {
		t.Fatalf("BindTaskThread(provisional) error = %v, want ErrThreadBusy", err)
	}

	current, ok := s.GetSession(session.ChatID, session.RequesterOpenID)
	if !ok || current.ThreadID != claimed.ThreadID || current.ActiveTaskID != claimed.ID {
		t.Fatalf("claimed selected task was disturbed: %+v, ok=%v", current, ok)
	}
	if task, _ := s.GetTask(provisional.ID); task.ThreadID != "" {
		t.Fatalf("losing provisional task thread = %q, want empty", task.ThreadID)
	}
}

func TestSelectSessionThreadWinsBindRace(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	session := domain.Session{ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "workspace", UpdatedAt: now}
	if err := s.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	task := domain.Task{ID: "task_a", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID, Workspace: session.Workspace, Status: domain.TaskQueued}
	if err := s.ClaimTask(task, session); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	errs := make(chan error, 2)
	go func() {
		<-start
		_, _, err := s.BindTaskThread(task.ID, "thread_a", domain.ThreadControlManaged, now.Add(time.Second))
		errs <- err
	}()
	go func() {
		<-start
		_, err := s.SelectSessionThread(session.ChatID, session.RequesterOpenID, session.Workspace, "thread_b", "", now.Add(2*time.Second))
		errs <- err
	}()
	close(start)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}

	current, ok := s.GetSession(session.ChatID, session.RequesterOpenID)
	if !ok || current.ThreadID != "thread_b" || current.ActiveTaskID != "" {
		t.Fatalf("selection lost bind race: %+v, ok=%v", current, ok)
	}
	bound, ok := s.GetTask(task.ID)
	if !ok || bound.ThreadID != "thread_a" {
		t.Fatalf("bound task = %+v, ok=%v", bound, ok)
	}
	if current.ThreadControls["thread_a"] != domain.ThreadControlManaged {
		t.Fatalf("background thread control = %q", current.ThreadControls["thread_a"])
	}
}

func TestEventLedgerAbortAllowsRetryAndCompletedPersists(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	state, started, err := s.BeginEvent("event_1")
	if err != nil || state != EventProcessing || !started {
		t.Fatalf("first BeginEvent() = (%q, %v, %v)", state, started, err)
	}
	state, started, err = s.BeginEvent("event_1")
	if err != nil || state != EventProcessing || started {
		t.Fatalf("concurrent BeginEvent() = (%q, %v, %v)", state, started, err)
	}
	if err := s.AbortEvent("event_1"); err != nil {
		t.Fatalf("AbortEvent() error = %v", err)
	}
	if _, ok := s.GetEventState("event_1"); ok {
		t.Fatal("aborted event remains in the ledger")
	}
	state, started, err = s.BeginEvent("event_1")
	if err != nil || state != EventProcessing || !started {
		t.Fatalf("retry BeginEvent() = (%q, %v, %v)", state, started, err)
	}
	if err := s.CompleteEvent("event_1"); err != nil {
		t.Fatalf("CompleteEvent() error = %v", err)
	}
	if err := s.AbortEvent("event_1"); err != nil {
		t.Fatalf("AbortEvent(completed) error = %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	state, started, err = reopened.BeginEvent("event_1")
	if err != nil || state != EventCompleted || started {
		t.Fatalf("reopened BeginEvent() = (%q, %v, %v)", state, started, err)
	}
}

func TestOpenMigratesVersionOneEvents(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, stateFileName)
	legacy := `{"version":1,"sessions":{"chat_1":{"chat_id":"chat_1","workspace":"main","thread_id":"shared-thread"}},"tasks":{},"event_ids":["event_1"]}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if state, ok := s.GetEventState("event_1"); !ok || state != EventCompleted {
		t.Fatalf("migrated event = (%q, %v)", state, ok)
	}
	if sessions := s.ListSessions(); len(sessions) != 0 {
		t.Fatalf("version 1 migration retained ownerless sessions: %+v", sessions)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted diskState
	if err := decodeJSONStrict(data, &persisted); err != nil {
		t.Fatalf("decode migrated state: %v", err)
	}
	if persisted.Version != stateVersion || len(persisted.Events) != 1 || persisted.Events[0].State != EventCompleted {
		t.Fatalf("persisted migration = %+v", persisted)
	}
}

func TestOpenMigratesVersionTwoAndClearsSessionThreads(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, stateFileName)
	legacy := `{"version":2,"sessions":{"chat_1":{"chat_id":"chat_1","workspace":"main","thread_id":"shared-thread"}},"tasks":{},"events":null}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if sessions := s.ListSessions(); len(sessions) != 0 {
		t.Fatalf("version 2 migration retained ownerless sessions: %+v", sessions)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted diskState
	if err := decodeJSONStrict(data, &persisted); err != nil {
		t.Fatalf("decode migrated state: %v", err)
	}
	if persisted.Version != stateVersion {
		t.Fatalf("persisted version = %d, want %d", persisted.Version, stateVersion)
	}
}

func TestOpenMigratesVersionThreeToUserScopedSessions(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, stateFileName)
	legacy := `{
  "version": 3,
  "sessions": {
    "chat_1": {"chat_id":"chat_1","workspace":"main","thread_id":"shared-thread","active_task_id":"task_b","updated_at":"2026-07-15T10:00:00Z"}
  },
  "tasks": {
    "task_a": {"id":"task_a","chat_id":"chat_1","requester_open_id":"ou_a","workspace":"main","prompt":"a","thread_id":"thread_a","status":"completed","created_at":"2026-07-15T08:00:00Z","updated_at":"2026-07-15T09:00:00Z"},
    "task_b": {"id":"task_b","chat_id":"chat_1","requester_open_id":"ou_b","workspace":"main","prompt":"b","thread_id":"thread_b","status":"running","created_at":"2026-07-15T09:00:00Z","updated_at":"2026-07-15T10:00:00Z"},
    "task_c": {"id":"task_c","chat_id":"chat_1","requester_open_id":"ou_c","workspace":"main","prompt":"c","thread_id":"shared_mixed","status":"completed","created_at":"2026-07-15T10:00:00Z","updated_at":"2026-07-15T11:00:00Z"},
    "task_d": {"id":"task_d","chat_id":"chat_1","requester_open_id":"ou_d","workspace":"main","prompt":"d","thread_id":"shared_mixed","status":"completed","created_at":"2026-07-15T11:00:00Z","updated_at":"2026-07-15T12:00:00Z"},
    "ownerless": {"id":"ownerless","chat_id":"chat_1","workspace":"main","prompt":"unknown","thread_id":"thread_unknown","status":"completed","created_at":"2026-07-15T07:00:00Z","updated_at":"2026-07-15T08:00:00Z"}
  },
  "events": []
}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	sessionA, okA := s.GetSession("chat_1", "ou_a")
	sessionB, okB := s.GetSession("chat_1", "ou_b")
	if !okA || sessionA.ThreadID != "thread_a" || sessionA.ActiveTaskID != "" {
		t.Fatalf("migrated session A = %+v, ok=%v", sessionA, okA)
	}
	if !okB || sessionB.ThreadID != "thread_b" || sessionB.ActiveTaskID != "task_b" {
		t.Fatalf("migrated session B = %+v, ok=%v", sessionB, okB)
	}
	if _, ok := s.GetSession("chat_1", ""); ok {
		t.Fatal("ownerless shared session survived migration")
	}
	if _, ok := s.GetSession("chat_1", "ou_c"); ok {
		t.Fatal("mixed-owner thread was assigned to user C")
	}
	if _, ok := s.GetSession("chat_1", "ou_d"); ok {
		t.Fatal("mixed-owner thread was assigned to user D")
	}
	for _, taskID := range []string{"task_c", "task_d"} {
		task, ok := s.GetTask(taskID)
		if !ok || task.ThreadID != "" || task.TurnID != "" {
			t.Fatalf("mixed-owner task %q retained routing IDs: %+v, ok=%v", taskID, task, ok)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted diskState
	if err := decodeJSONStrict(data, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Version != stateVersion || len(persisted.Sessions) != 2 {
		t.Fatalf("persisted version 3 migration = %+v", persisted)
	}
}

func TestOpenMigratesVersionFourThreadControls(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, stateFileName)
	managedKey := sessionKey("chat_1", "ou_managed")
	releasedKey := sessionKey("chat_1", "ou_released")
	uncontrolledKey := sessionKey("chat_1", "ou_uncontrolled")
	legacy := `{
  "version": 4,
  "sessions": {
    "` + managedKey + `": {"chat_id":"chat_1","requester_open_id":"ou_managed","workspace":"main","thread_id":"thread_managed","thread_managed":true,"watch_enabled":true,"updated_at":"2026-07-15T10:00:00Z"},
    "` + releasedKey + `": {"chat_id":"chat_1","requester_open_id":"ou_released","workspace":"main","thread_id":"thread_released","thread_managed":true,"thread_released":true,"updated_at":"2026-07-15T11:00:00Z"},
    "` + uncontrolledKey + `": {"chat_id":"chat_1","requester_open_id":"ou_uncontrolled","workspace":"main","thread_id":"thread_uncontrolled","updated_at":"2026-07-15T12:00:00Z"}
  },
  "tasks": {},
  "events": []
}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	managed, ok := s.GetSession("chat_1", "ou_managed")
	if !ok || managed.ThreadControls["thread_managed"] != domain.ThreadControlManaged || !managed.WatchEnabled {
		t.Fatalf("managed v4 session = %+v, ok=%v", managed, ok)
	}
	released, ok := s.GetSession("chat_1", "ou_released")
	if !ok || released.ThreadControls["thread_released"] != domain.ThreadControlReleased {
		t.Fatalf("released v4 session = %+v, ok=%v", released, ok)
	}
	uncontrolled, ok := s.GetSession("chat_1", "ou_uncontrolled")
	if !ok || uncontrolled.ThreadControls != nil {
		t.Fatalf("uncontrolled v4 session = %+v, ok=%v", uncontrolled, ok)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted diskState
	if err := decodeJSONStrict(data, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Version != stateVersion {
		t.Fatalf("persisted version = %d, want %d", persisted.Version, stateVersion)
	}
}

func TestCloneStateDeepCopiesThreadControls(t *testing.T) {
	t.Parallel()

	key := sessionKey("chat_1", "ou_user")
	state := newDiskState()
	state.Sessions[key] = domain.Session{
		ChatID:          "chat_1",
		RequesterOpenID: "ou_user",
		Workspace:       "main",
		ThreadControls: map[string]domain.ThreadControlState{
			"thread_1": domain.ThreadControlManaged,
		},
	}

	cloned := cloneState(state)
	clonedSession := cloned.Sessions[key]
	clonedSession.ThreadControls["thread_1"] = domain.ThreadControlReleased
	clonedSession.ThreadControls["thread_2"] = domain.ThreadControlManaged

	original := state.Sessions[key].ThreadControls
	if original["thread_1"] != domain.ThreadControlManaged {
		t.Fatalf("original thread_1 state = %q", original["thread_1"])
	}
	if _, exists := original["thread_2"]; exists {
		t.Fatal("clone mutation added thread_2 to original state")
	}
}

func TestOpenCurrentVersionPreservesSessionThread(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.SaveSession(domain.Session{ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "main", ThreadID: "own-thread"}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if session, ok := second.GetSession("chat_1", "ou_user"); !ok || session.ThreadID != "own-thread" {
		t.Fatalf("current session thread = %+v, ok=%v", session, ok)
	}
}

func TestOpenMigratesVersionFivePermissionState(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	session := domain.Session{
		ChatID: "chat_v5", RequesterOpenID: "ou_v5", Workspace: "main", ThreadID: "thread_v5",
		ThreadControls: map[string]domain.ThreadControlState{"thread_v5": domain.ThreadControlManaged},
	}
	legacy := diskState{
		Version:  threadOwnershipStateVersion,
		Sessions: map[string]domain.Session{sessionKey(session.ChatID, session.RequesterOpenID): session},
		Tasks:    map[string]domain.Task{},
		Events:   []eventRecord{},
	}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, stateFileName)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	opened, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	migratedSession, ok := opened.GetSession(session.ChatID, session.RequesterOpenID)
	if !ok || migratedSession.ThreadID != session.ThreadID || migratedSession.ThreadControls[session.ThreadID] != domain.ThreadControlManaged || migratedSession.PermissionMode != "" {
		t.Fatalf("migrated session = %+v, ok=%v", migratedSession, ok)
	}
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}

	persistedData, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted diskState
	if err := decodeJSONStrict(persistedData, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Version != stateVersion {
		t.Fatalf("migrated version = %d, want %d", persisted.Version, stateVersion)
	}
}

func TestOpenCurrentVersionPreservesMultipleActiveThreads(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	session := domain.Session{
		ChatID: "chat_1", RequesterOpenID: "ou_user", Workspace: "main", ThreadID: "thread_a", UpdatedAt: now,
	}
	if err := first.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	taskA := domain.Task{
		ID: "task_a", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, ThreadID: "thread_a", Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := first.ClaimTask(taskA, session); err != nil {
		t.Fatal(err)
	}
	if err := first.UpdateTask(taskA.ID, func(task *domain.Task) error {
		task.Status = domain.TaskRunning
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	selectedB, err := first.SelectSessionThread(
		session.ChatID, session.RequesterOpenID, session.Workspace, "thread_b", domain.ThreadControlManaged, now,
	)
	if err != nil {
		t.Fatal(err)
	}
	taskB := domain.Task{
		ID: "task_b", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, ThreadID: "thread_b", Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := first.ClaimTask(taskB, selectedB); err != nil {
		t.Fatal(err)
	}
	path := first.Path()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted diskState
	if err := decodeJSONStrict(data, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Version != stateVersion {
		t.Fatalf("persisted version = %d, want %d", persisted.Version, stateVersion)
	}

	second, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	reopened, ok := second.GetSession(session.ChatID, session.RequesterOpenID)
	if !ok || reopened.ThreadID != taskB.ThreadID || reopened.ActiveTaskID != taskB.ID {
		t.Fatalf("reopened session = %+v, ok=%v", reopened, ok)
	}
	if storedA, ok := second.GetTask(taskA.ID); !ok || storedA.Status != domain.TaskRunning {
		t.Fatalf("reopened task A = %+v, ok=%v", storedA, ok)
	}
	if storedB, ok := second.GetTask(taskB.ID); !ok || storedB.Status != domain.TaskQueued {
		t.Fatalf("reopened task B = %+v, ok=%v", storedB, ok)
	}
}

func TestOpenMakesAbandonedProcessingEventRetryable(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, started, err := first.BeginEvent("event_1"); err != nil || !started {
		t.Fatalf("BeginEvent() = started %v, error %v", started, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	state, started, err := second.BeginEvent("event_1")
	if err != nil || state != EventProcessing || !started {
		t.Fatalf("recovered BeginEvent() = (%q, %v, %v)", state, started, err)
	}
}

func TestMaxTasksPrunesOldestTerminalButKeepsActiveAndNonTerminal(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{MaxTasks: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	base := time.Now().UTC().Add(-time.Hour)
	old := domain.Task{ID: "old", ChatID: "chat_old", RequesterOpenID: "ou_user", Status: domain.TaskCompleted, CreatedAt: base, UpdatedAt: base}
	protected := domain.Task{ID: "protected", ChatID: "chat_active", RequesterOpenID: "ou_user", Status: domain.TaskCompleted, CreatedAt: base.Add(time.Minute), UpdatedAt: base.Add(time.Minute)}
	running := domain.Task{ID: "running", ChatID: "chat_running", RequesterOpenID: "ou_user", Status: domain.TaskRunning, CreatedAt: base.Add(2 * time.Minute), UpdatedAt: base.Add(2 * time.Minute)}
	if err := s.SaveTask(old); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSession(domain.Session{ChatID: protected.ChatID, RequesterOpenID: protected.RequesterOpenID, Workspace: "workspace", ActiveTaskID: protected.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTask(protected); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTask(running); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.GetTask(old.ID); ok {
		t.Fatal("oldest unprotected terminal task was not pruned")
	}
	if _, ok := s.GetTask(protected.ID); !ok {
		t.Fatal("active terminal task was pruned")
	}
	if _, ok := s.GetTask(running.ID); !ok {
		t.Fatal("non-terminal task was pruned")
	}
}

func TestStoreProcessLockAndClose(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, Options{}); !errors.Is(err, ErrStoreLocked) {
		t.Fatalf("second Open() error = %v, want ErrStoreLocked", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := first.SaveSession(domain.Session{ChatID: "chat", RequesterOpenID: "ou_user", Workspace: "workspace"}); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("write after Close() error = %v, want ErrStoreClosed", err)
	}
	second, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("Open() after Close error = %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
}

func TestStorePersistsPermissionStateAndTaskSnapshot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	session := domain.Session{
		ChatID: "chat_permissions", RequesterOpenID: "ou_permissions", Workspace: "main",
		PermissionMode:    domain.PermissionFullAccess,
		PermissionsCardID: "permissions_card_1", PermissionsCardMessageID: "om_permissions_1",
		PermissionsFullAccessAllowed: true, UpdatedAt: now,
	}
	if err := first.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	task := domain.Task{
		ID: "task_permissions", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, Prompt: "run", PermissionMode: domain.PermissionFullAccess,
		Sandbox: "danger-full-access", ApprovalPolicy: "never", ApprovalsReviewer: "user",
		Status: domain.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	if err := first.SaveTask(task); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	gotSession, ok := reopened.GetSession(session.ChatID, session.RequesterOpenID)
	if !ok || !reflect.DeepEqual(gotSession, session) {
		t.Fatalf("reopened permission session = (%+v, %v), want %+v", gotSession, ok, session)
	}
	gotTask, ok := reopened.GetTask(task.ID)
	if !ok || gotTask != task {
		t.Fatalf("reopened permission task = (%+v, %v), want %+v", gotTask, ok, task)
	}
}

func TestStoreRejectsInvalidPermissionStateAndSnapshots(t *testing.T) {
	t.Parallel()

	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	sessionTests := []struct {
		name   string
		mutate func(*domain.Session)
	}{
		{name: "invalid mode", mutate: func(session *domain.Session) { session.PermissionMode = "root" }},
		{name: "incomplete card binding", mutate: func(session *domain.Session) { session.PermissionsCardID = "permissions_card" }},
		{name: "authorization without card", mutate: func(session *domain.Session) { session.PermissionsFullAccessAllowed = true }},
	}
	for index, test := range sessionTests {
		t.Run("session "+test.name, func(t *testing.T) {
			session := domain.Session{
				ChatID: fmt.Sprintf("chat_invalid_permissions_%d", index), RequesterOpenID: "ou_user", Workspace: "main",
			}
			test.mutate(&session)
			if err := s.SaveSession(session); err == nil {
				t.Fatalf("SaveSession() accepted %+v", session)
			}
			if _, ok := s.GetSession(session.ChatID, session.RequesterOpenID); ok {
				t.Fatal("invalid permission session was persisted")
			}
		})
	}

	taskTests := []struct {
		name   string
		mutate func(*domain.Task)
	}{
		{name: "invalid mode", mutate: func(task *domain.Task) { task.PermissionMode = "root" }},
		{name: "mode without snapshot", mutate: func(task *domain.Task) { task.PermissionMode = domain.PermissionUnattended }},
		{name: "partial snapshot", mutate: func(task *domain.Task) { task.Sandbox = "workspace-write" }},
		{name: "invalid sandbox", mutate: func(task *domain.Task) {
			task.Sandbox, task.ApprovalPolicy, task.ApprovalsReviewer = "host-write", "never", "user"
		}},
		{name: "invalid approval policy", mutate: func(task *domain.Task) {
			task.Sandbox, task.ApprovalPolicy, task.ApprovalsReviewer = "workspace-write", "always", "user"
		}},
		{name: "invalid reviewer", mutate: func(task *domain.Task) {
			task.Sandbox, task.ApprovalPolicy, task.ApprovalsReviewer = "workspace-write", "never", "administrator"
		}},
		{name: "mode snapshot mismatch", mutate: func(task *domain.Task) {
			task.PermissionMode = domain.PermissionManual
			task.Sandbox, task.ApprovalPolicy, task.ApprovalsReviewer = "workspace-write", "never", "user"
		}},
	}
	for index, test := range taskTests {
		t.Run("task "+test.name, func(t *testing.T) {
			task := domain.Task{
				ID: fmt.Sprintf("task_invalid_permissions_%d", index), ChatID: "chat", RequesterOpenID: "ou_user",
				Workspace: "main", Status: domain.TaskQueued,
			}
			test.mutate(&task)
			if err := s.SaveTask(task); err == nil {
				t.Fatalf("SaveTask() accepted %+v", task)
			}
			if _, ok := s.GetTask(task.ID); ok {
				t.Fatal("invalid permission snapshot was persisted")
			}
		})
	}
}
