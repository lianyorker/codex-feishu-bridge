package bridge

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	"github.com/lianyorker/codex-feishu-bridge/internal/store"
)

func TestTaskListRefreshCoalescesTerminalStateWhilePatchBlocked(t *testing.T) {
	messenger := newBlockingTaskListMessenger()
	t.Cleanup(messenger.unblock)
	service, state, session, task := newTaskListRefreshService(t, messenger)
	installTaskListRefreshListing(service, session, time.Now().Add(sessionListingTTL), task.ID)

	assertTaskListRefreshReturns(t, func() {
		service.refreshTaskListingForTask(task.ID, "")
	})
	waitForRaceSignal(t, messenger.started, "initial task-list PATCH did not start")

	if err := state.UpdateTask(task.ID, func(current *domain.Task) error {
		current.Status = domain.TaskCompleted
		current.Summary = "terminal result"
		current.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertTaskListRefreshReturns(t, func() {
		service.refreshTaskListingForTask(task.ID, "")
	})

	messenger.unblock()
	waitFor(t, func() bool {
		view, ok := messenger.lastTaskListUpdate()
		return ok && len(view.Options) == 1 &&
			view.Options[0].Status == domain.TaskCompleted &&
			!view.Options[0].CanCancel
	})
}

func TestTaskListRefreshSurvivesExpiredNumericListing(t *testing.T) {
	messenger := &fakeMessenger{}
	service, state, session, task := newTaskListRefreshService(t, messenger)
	installTaskListRefreshListing(service, session, time.Now().Add(-time.Second), task.ID)

	if err := state.UpdateTask(task.ID, func(current *domain.Task) error {
		current.Status = domain.TaskCompleted
		current.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	service.refreshTaskListingForTask(task.ID, "")
	waitFor(t, func() bool {
		messenger.mu.Lock()
		defer messenger.mu.Unlock()
		if len(messenger.taskListUpdates) == 0 {
			return false
		}
		view := messenger.taskListUpdates[len(messenger.taskListUpdates)-1]
		return len(view.Options) == 1 &&
			view.Options[0].Status == domain.TaskCompleted &&
			!view.Options[0].CanCancel
	})

	_, resolveErr := service.resolveOwnedTask(session.ChatID, session.RequesterOpenID, "1")
	if resolveErr == nil {
		t.Fatal("resolveOwnedTask() accepted an expired numeric task reference")
	}
	sendTaskCenterMessage(t, service, "expired-refresh-status", "/status 1")
	replies := messengerReplies(messenger)
	if len(replies) == 0 {
		t.Fatal("/status 1 did not reply")
	}
	if got := replies[len(replies)-1]; got != resolveErr.Error() {
		t.Fatalf("/status 1 reply = %q, want %q", got, resolveErr)
	}
}

func TestTaskListRefreshRetriesFailedPatches(t *testing.T) {
	messenger := &retryTaskListMessenger{
		fakeMessenger: &fakeMessenger{},
		failures:      2,
	}
	service, state, session, task := newTaskListRefreshService(t, messenger)
	installTaskListRefreshListing(service, session, time.Now().Add(sessionListingTTL), task.ID)

	if err := state.UpdateTask(task.ID, func(current *domain.Task) error {
		current.Status = domain.TaskCompleted
		current.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	service.refreshTaskListingForTask(task.ID, "")

	waitFor(t, func() bool {
		attempts := messenger.attemptCount()
		service.mu.Lock()
		listing := service.taskListings[taskListingKey(session.ChatID, session.RequesterOpenID)]
		service.mu.Unlock()
		return attempts >= 3 && !listing.refreshRunning && !listing.refreshDirty
	})
	if got := messenger.attemptCount(); got != 3 {
		t.Fatalf("UpdateTaskListCard() attempts = %d, want 3", got)
	}
	view, ok := messenger.lastTaskListUpdate()
	if !ok || len(view.Options) != 1 || view.Options[0].Status != domain.TaskCompleted {
		t.Fatalf("successful task-list update = %#v, ok=%v", view, ok)
	}
}

func TestTaskListRefreshKeepsDirtyStateAfterRetryExhaustion(t *testing.T) {
	messenger := &retryTaskListMessenger{
		fakeMessenger: &fakeMessenger{},
		failures:      taskListUpdateRetries,
	}
	service, _, session, task := newTaskListRefreshService(t, messenger)
	installTaskListRefreshListing(service, session, time.Now().Add(sessionListingTTL), task.ID)

	service.refreshTaskListingForTask(task.ID, "")
	waitFor(t, func() bool {
		service.mu.Lock()
		listing := service.taskListings[taskListingKey(session.ChatID, session.RequesterOpenID)]
		service.mu.Unlock()
		return messenger.attemptCount() == taskListUpdateRetries &&
			!listing.refreshRunning && listing.refreshDirty
	})

	service.refreshTaskListingForTask(task.ID, "")
	waitFor(t, func() bool {
		service.mu.Lock()
		listing := service.taskListings[taskListingKey(session.ChatID, session.RequesterOpenID)]
		service.mu.Unlock()
		return messenger.attemptCount() == taskListUpdateRetries+1 &&
			!listing.refreshRunning && !listing.refreshDirty
	})
}

func TestTaskListingViewRejectsAnyMissingTask(t *testing.T) {
	messenger := &fakeMessenger{}
	service, _, session, task := newTaskListRefreshService(t, messenger)

	for _, taskIDs := range [][]string{
		{"task_missing_first", task.ID},
		{task.ID, "task_missing_last"},
	} {
		listing := taskListRefreshListing(session, time.Now().Add(sessionListingTTL), taskIDs...)
		view, complete := service.taskListingView(listing)
		if complete {
			t.Fatalf("taskListingView(%v) reported a complete view: %#v", taskIDs, view)
		}
		if len(view.Options) != 0 {
			t.Fatalf("taskListingView(%v) returned a partial shifted view: %#v", taskIDs, view)
		}
	}
}

type blockingTaskListMessenger struct {
	*fakeMessenger
	started     chan struct{}
	release     chan struct{}
	startOnce   sync.Once
	releaseOnce sync.Once
}

func newBlockingTaskListMessenger() *blockingTaskListMessenger {
	return &blockingTaskListMessenger{
		fakeMessenger: &fakeMessenger{},
		started:       make(chan struct{}),
		release:       make(chan struct{}),
	}
}

func (m *blockingTaskListMessenger) UpdateTaskListCard(
	ctx context.Context,
	messageID string,
	view domain.TaskListView,
) error {
	m.startOnce.Do(func() { close(m.started) })
	select {
	case <-m.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return m.fakeMessenger.UpdateTaskListCard(ctx, messageID, view)
}

func (m *blockingTaskListMessenger) unblock() {
	m.releaseOnce.Do(func() { close(m.release) })
}

type retryTaskListMessenger struct {
	*fakeMessenger
	attemptMu sync.Mutex
	attempts  int
	failures  int
}

func (m *retryTaskListMessenger) UpdateTaskListCard(
	ctx context.Context,
	messageID string,
	view domain.TaskListView,
) error {
	m.attemptMu.Lock()
	m.attempts++
	attempt := m.attempts
	m.attemptMu.Unlock()
	if attempt <= m.failures {
		return errors.New("injected task-list PATCH failure")
	}
	return m.fakeMessenger.UpdateTaskListCard(ctx, messageID, view)
}

func (m *retryTaskListMessenger) attemptCount() int {
	m.attemptMu.Lock()
	defer m.attemptMu.Unlock()
	return m.attempts
}

func (m *fakeMessenger) lastTaskListUpdate() (domain.TaskListView, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.taskListUpdates) == 0 {
		return domain.TaskListView{}, false
	}
	return m.taskListUpdates[len(m.taskListUpdates)-1], true
}

func newTaskListRefreshService(
	t *testing.T,
	messenger Messenger,
) (*Service, *store.Store, domain.Session, domain.Task) {
	t.Helper()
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
		ID: "task_refresh_123456789", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		Workspace: session.Workspace, Prompt: "refresh task", ThreadID: "thread-refresh",
		Status: domain.TaskRunning, CreatedAt: now.Add(-time.Minute), UpdatedAt: now,
	}
	if err := state.SaveTask(task); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	service, err := NewService(ctx, cfg, state, newFakeCodex(), messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	return service, state, session, task
}

func installTaskListRefreshListing(
	service *Service,
	session domain.Session,
	expiresAt time.Time,
	taskIDs ...string,
) {
	listing := taskListRefreshListing(session, expiresAt, taskIDs...)
	service.mu.Lock()
	service.taskListings[taskListingKey(session.ChatID, session.RequesterOpenID)] = listing
	service.mu.Unlock()
}

func taskListRefreshListing(
	session domain.Session,
	expiresAt time.Time,
	taskIDs ...string,
) taskListing {
	return taskListing{
		ID: "task-list-refresh", ChatID: session.ChatID, RequesterOpenID: session.RequesterOpenID,
		CardMessageID: "task-list-card-refresh", Mode: "all", Page: 1, TotalPages: 1,
		TaskIDs: append([]string(nil), taskIDs...), ExpiresAt: expiresAt,
	}
}

func assertTaskListRefreshReturns(t *testing.T, refresh func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		refresh()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(250 * time.Millisecond):
		t.Fatal("task-list refresh scheduling blocked on PATCH")
	}
}
