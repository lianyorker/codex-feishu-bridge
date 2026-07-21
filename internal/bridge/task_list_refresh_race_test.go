package bridge

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

func TestTaskListRefreshCatchesStateChangeWhileSendingCard(t *testing.T) {
	messenger := newBlockingTaskListSendMessenger()
	t.Cleanup(messenger.unblock)
	service, state, _, task := newTaskListRefreshService(t, messenger)

	done := make(chan error, 1)
	go func() {
		done <- service.handleTasks(context.Background(), Message{
			EventID: "tasks-send-race", MessageID: "message-tasks-send-race",
			ChatID: task.ChatID, SenderOpenID: task.RequesterOpenID,
		}, "all")
	}()
	waitForRaceSignal(t, messenger.started, "task-list send did not start")

	if err := state.UpdateTask(task.ID, func(current *domain.Task) error {
		current.Status = domain.TaskCompleted
		current.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	messenger.unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool {
		view, ok := messenger.lastTaskListUpdate()
		return ok && len(view.Options) == 1 &&
			view.Options[0].Status == domain.TaskCompleted &&
			!view.Options[0].CanCancel
	})
}

func TestTaskListSendFailureKeepsPreviousListing(t *testing.T) {
	messenger := &failingTaskListSendMessenger{
		fakeMessenger: &fakeMessenger{},
		err:           errors.New("injected task-list send failure"),
	}
	service, _, session, task := newTaskListRefreshService(t, messenger)
	previous := taskListRefreshListing(session, time.Now().Add(sessionListingTTL), task.ID)
	previous.ID = "previous-listing"
	previous.CardMessageID = "previous-card"
	service.mu.Lock()
	service.taskListings[taskListingKey(session.ChatID, session.RequesterOpenID)] = previous
	service.mu.Unlock()

	err := service.handleTasks(context.Background(), Message{
		EventID: "tasks-send-failure", MessageID: "message-tasks-send-failure",
		ChatID: session.ChatID, SenderOpenID: session.RequesterOpenID,
	}, "all")
	if err == nil {
		t.Fatal("handleTasks() accepted a failed task-list send")
	}

	service.mu.Lock()
	current := service.taskListings[taskListingKey(session.ChatID, session.RequesterOpenID)]
	service.mu.Unlock()
	if current.ID != previous.ID || current.CardMessageID != previous.CardMessageID ||
		len(current.TaskIDs) != 1 || current.TaskIDs[0] != task.ID {
		t.Fatalf("previous task listing was replaced after send failure: %#v", current)
	}
	resolved, resolveErr := service.resolveOwnedTask(session.ChatID, session.RequesterOpenID, "1")
	if resolveErr != nil || resolved.ID != task.ID {
		t.Fatalf("previous numeric snapshot = (%#v, %v)", resolved, resolveErr)
	}
}

func TestTaskListRefreshesDifferentChatsIndependently(t *testing.T) {
	messenger := newSplitTaskListMessenger()
	t.Cleanup(messenger.unblockFirst)
	service, state, firstSession, firstTask := newTaskListRefreshService(t, messenger)
	firstListing := taskListRefreshListing(
		firstSession, time.Now().Add(sessionListingTTL), firstTask.ID,
	)
	firstListing.CardMessageID = "task-list-card-first"

	now := time.Now().UTC()
	secondSession := domain.Session{
		ChatID: "chat-2", RequesterOpenID: firstSession.RequesterOpenID,
		Workspace: firstSession.Workspace, UpdatedAt: now,
	}
	if err := state.SaveSession(secondSession); err != nil {
		t.Fatal(err)
	}
	secondTask := domain.Task{
		ID: "task_refresh_second_123", ChatID: secondSession.ChatID,
		RequesterOpenID: secondSession.RequesterOpenID, Workspace: secondSession.Workspace,
		Prompt: "second refresh task", ThreadID: "thread-refresh-second",
		Status: domain.TaskRunning, CreatedAt: now.Add(-time.Minute), UpdatedAt: now,
	}
	if err := state.SaveTask(secondTask); err != nil {
		t.Fatal(err)
	}
	secondListing := taskListRefreshListing(
		secondSession, time.Now().Add(sessionListingTTL), secondTask.ID,
	)
	secondListing.CardMessageID = "task-list-card-second"

	service.mu.Lock()
	service.taskListings[taskListingKey(firstSession.ChatID, firstSession.RequesterOpenID)] = firstListing
	service.taskListings[taskListingKey(secondSession.ChatID, secondSession.RequesterOpenID)] = secondListing
	service.mu.Unlock()

	service.refreshTaskListingForTask(firstTask.ID, "")
	waitForRaceSignal(t, messenger.firstStarted, "first chat PATCH did not start")
	service.refreshTaskListingForTask(secondTask.ID, "")
	waitForRaceSignal(t, messenger.secondUpdated, "second chat PATCH was blocked by the first chat")
}

type blockingTaskListSendMessenger struct {
	*fakeMessenger
	started     chan struct{}
	release     chan struct{}
	startOnce   sync.Once
	releaseOnce sync.Once
}

func newBlockingTaskListSendMessenger() *blockingTaskListSendMessenger {
	return &blockingTaskListSendMessenger{
		fakeMessenger: &fakeMessenger{},
		started:       make(chan struct{}),
		release:       make(chan struct{}),
	}
}

func (m *blockingTaskListSendMessenger) SendTaskListCard(
	ctx context.Context,
	chatID string,
	view domain.TaskListView,
) (string, error) {
	m.startOnce.Do(func() { close(m.started) })
	select {
	case <-m.release:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return m.fakeMessenger.SendTaskListCard(ctx, chatID, view)
}

func (m *blockingTaskListSendMessenger) unblock() {
	m.releaseOnce.Do(func() { close(m.release) })
}

type failingTaskListSendMessenger struct {
	*fakeMessenger
	err error
}

func (m *failingTaskListSendMessenger) SendTaskListCard(
	context.Context,
	string,
	domain.TaskListView,
) (string, error) {
	return "", m.err
}

type splitTaskListMessenger struct {
	*fakeMessenger
	firstStarted  chan struct{}
	firstRelease  chan struct{}
	secondUpdated chan struct{}
	firstOnce     sync.Once
	releaseOnce   sync.Once
	secondOnce    sync.Once
}

func newSplitTaskListMessenger() *splitTaskListMessenger {
	return &splitTaskListMessenger{
		fakeMessenger: &fakeMessenger{},
		firstStarted:  make(chan struct{}),
		firstRelease:  make(chan struct{}),
		secondUpdated: make(chan struct{}),
	}
}

func (m *splitTaskListMessenger) UpdateTaskListCard(
	ctx context.Context,
	messageID string,
	view domain.TaskListView,
) error {
	if messageID == "task-list-card-first" {
		m.firstOnce.Do(func() { close(m.firstStarted) })
		select {
		case <-m.firstRelease:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if messageID == "task-list-card-second" {
		m.secondOnce.Do(func() { close(m.secondUpdated) })
	}
	return m.fakeMessenger.UpdateTaskListCard(ctx, messageID, view)
}

func (m *splitTaskListMessenger) unblockFirst() {
	m.releaseOnce.Do(func() { close(m.firstRelease) })
}
