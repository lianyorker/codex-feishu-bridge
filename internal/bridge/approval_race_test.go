package bridge

import (
	"context"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/codex"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

func TestApprovalResolutionCannotOverwriteTerminalCardWithStaleRunningSnapshot(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "approval-resolution-card-race")
	probe := fixture.sendSafeFileApproval(t, task, "approval-resolution-card-request")
	approval := waitForApproval(t, fixture.messenger, task.ID)
	runtime := fixture.service.runtimeForTask(task.ID)
	if runtime == nil {
		t.Fatal("task runtime is missing")
	}

	runningSnapshotRead := make(chan struct{})
	releaseRunningSnapshot := make(chan struct{})
	runningSnapshotResumed := make(chan struct{})
	runningReleased := false
	defer func() {
		if !runningReleased {
			close(releaseRunningSnapshot)
		}
	}()
	fixture.service.store = &blockingRunningSnapshotStore{
		StateStore: fixture.service.store,
		taskID:     task.ID,
		read:       runningSnapshotRead,
		release:    releaseRunningSnapshot,
		resumed:    runningSnapshotResumed,
	}

	terminalCardStarted := make(chan struct{})
	releaseTerminalCard := make(chan struct{})
	terminalReleased := false
	defer func() {
		if !terminalReleased {
			close(releaseTerminalCard)
		}
	}()
	fixture.service.messenger = &blockingTerminalCardMessenger{
		fakeMessenger: fixture.messenger,
		started:       terminalCardStarted,
		release:       releaseTerminalCard,
	}

	finalizationLogStarted := make(chan struct{})
	releaseFinalizationLog := make(chan struct{})
	finalizationReleased := false
	defer func() {
		if !finalizationReleased {
			close(releaseFinalizationLog)
		}
	}()
	fixture.service.logger = slog.New(&blockingTaskFinishedHandler{
		started: finalizationLogStarted,
		release: releaseFinalizationLog,
	})
	updatesBeforeRace := fixture.messenger.updateCount()

	var actionResult ActionResult
	var actionErr error
	actionDone := make(chan struct{})
	go func() {
		actionResult, actionErr = fixture.service.HandleCardAction(fixture.ctx, CardAction{
			EventID: "approval-resolution-card-action", ChatID: task.ChatID,
			MessageID: task.CardMessageID, OperatorOpenID: task.RequesterOpenID,
			TaskID: task.ID, ApprovalID: approval.ID, Action: "approve",
		})
		close(actionDone)
	}()

	waitForRaceSignal(t, runningSnapshotRead, "approval resolution did not read the Running snapshot")
	fixture.completeTask(t, domain.TaskCompleted)
	waitForRaceSignal(t, terminalCardStarted, "terminal card update did not start")

	close(releaseRunningSnapshot)
	runningReleased = true
	waitForRaceSignal(t, runningSnapshotResumed, "stale Running card update was not released")
	select {
	case <-actionDone:
		t.Fatal("approval resolution completed while terminal card held cardMu")
	default:
	}

	close(releaseTerminalCard)
	terminalReleased = true
	waitForRaceSignal(t, finalizationLogStarted, "task finalization did not reach the post-card barrier")
	waitForRaceSignal(t, actionDone, "approval resolution did not finish after terminal card update")
	if actionErr != nil || actionResult.Message != "已批准" {
		t.Fatalf("HandleCardAction() = (%+v, %v), want 已批准", actionResult, actionErr)
	}
	if got := probe.decision(t); got != "accept" {
		t.Fatalf("approval decision = %q, want accept", got)
	}

	close(releaseFinalizationLog)
	finalizationReleased = true
	waitForRaceSignal(t, runtime.finished, "task finalization did not finish")
	assertTerminalUpdatesRemainTerminal(t, fixture, task, updatesBeforeRace)
}

func TestFileApprovalLatePatchCannotResurrectFinalizedTask(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	observedStore := &taskReadObservedStore{StateStore: fixture.service.store}
	fixture.service.store = observedStore
	task := fixture.startTask(t, "late-patch-after-finalize")
	taskRead := observedStore.observe(task.ID)
	runtime := fixture.service.runtimeForTask(task.ID)
	if runtime == nil {
		t.Fatal("task runtime is missing")
	}

	terminalCardStarted := make(chan struct{})
	releaseTerminalCard := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(releaseTerminalCard)
		}
	}()
	fixture.service.messenger = &blockingTerminalCardMessenger{
		fakeMessenger: fixture.messenger,
		started:       terminalCardStarted,
		release:       releaseTerminalCard,
	}
	updatesBeforeRace := fixture.messenger.updateCount()

	approvalAllocated := make(chan struct{}, 1)
	fixture.service.newID = func(prefix string) (string, error) {
		if prefix == "approval" {
			select {
			case approvalAllocated <- struct{}{}:
			default:
			}
		}
		return prefix + "_late_patch_race", nil
	}
	probe := newApprovalProbe(t, "late-patch-finalized-request", codex.MethodFileApproval, map[string]any{
		"threadId":  task.ThreadID,
		"turnId":    task.TurnID,
		"itemId":    "late-patch-finalized-item",
		"grantRoot": fixture.workspace,
	})
	handlerDone := make(chan struct{})
	go func() {
		fixture.service.handleServerRequest(runtime, probe.event.Request)
		close(handlerDone)
	}()

	waitForRaceSignal(t, taskRead, "file approval did not read the active task")
	fixture.completeTask(t, domain.TaskCompleted)
	waitForRaceSignal(t, terminalCardStarted, "terminal card update did not start")
	if current, ok := fixture.state.GetTask(task.ID); !ok || current.Status != domain.TaskCompleted {
		t.Fatalf("task before late patch = %+v, ok=%v", current, ok)
	}

	fixture.service.handleCodexEvent(lateFilePatchEvent(t, task, "late-patch-finalized-item", fixture.workspace))
	select {
	case <-approvalAllocated:
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("late-patch approval handler did not resolve")
	}
	close(releaseTerminalCard)
	released = true
	waitForRaceSignal(t, handlerDone, "late-patch approval handler did not finish")
	waitForRaceSignal(t, runtime.finished, "task finalization did not finish")

	assertApprovalDidNotResurrectTask(t, fixture, task, domain.TaskCompleted, updatesBeforeRace)
	stopTestApprovals(fixture.service)
}

func TestFileApprovalResolvedBeforeLatePatchCannotRegister(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	observedStore := &taskReadObservedStore{StateStore: fixture.service.store}
	fixture.service.store = observedStore
	task := fixture.startTask(t, "late-patch-after-resolved")
	taskRead := observedStore.observe(task.ID)
	runtime := fixture.service.runtimeForTask(task.ID)
	if runtime == nil {
		t.Fatal("task runtime is missing")
	}
	updatesBeforeRace := fixture.messenger.updateCount()

	probe := newApprovalProbe(t, "late-patch-resolved-request", codex.MethodFileApproval, map[string]any{
		"threadId":  task.ThreadID,
		"turnId":    task.TurnID,
		"itemId":    "late-patch-resolved-item",
		"grantRoot": fixture.workspace,
	})
	handlerDone := make(chan struct{})
	go func() {
		fixture.service.handleServerRequest(runtime, probe.event.Request)
		close(handlerDone)
	}()

	waitForRaceSignal(t, taskRead, "file approval did not read the active task")
	fixture.service.handleServerRequestResolved(rawJSON(t, map[string]any{
		"threadId":  task.ThreadID,
		"requestId": "late-patch-resolved-request",
	}))
	fixture.service.handleCodexEvent(lateFilePatchEvent(t, task, "late-patch-resolved-item", fixture.workspace))
	waitForRaceSignal(t, handlerDone, "resolved late-patch approval handler did not finish")

	assertApprovalDidNotResurrectTask(t, fixture, task, domain.TaskRunning, updatesBeforeRace)
	stopTestApprovals(fixture.service)
	fixture.completeTask(t, domain.TaskCompleted)
}

type taskReadObservedStore struct {
	StateStore
	mu          sync.Mutex
	observation *taskReadObservation
}

type blockingRunningSnapshotStore struct {
	StateStore
	taskID  string
	read    chan struct{}
	release <-chan struct{}
	resumed chan struct{}
	once    sync.Once
}

func (s *blockingRunningSnapshotStore) GetTask(taskID string) (domain.Task, bool) {
	task, ok := s.StateStore.GetTask(taskID)
	if ok && taskID == s.taskID && task.Status == domain.TaskRunning {
		s.once.Do(func() {
			close(s.read)
			<-s.release
			close(s.resumed)
		})
	}
	return task, ok
}

type taskReadObservation struct {
	taskID string
	seen   chan struct{}
	once   sync.Once
}

func (s *taskReadObservedStore) observe(taskID string) <-chan struct{} {
	observation := &taskReadObservation{taskID: taskID, seen: make(chan struct{})}
	s.mu.Lock()
	s.observation = observation
	s.mu.Unlock()
	return observation.seen
}

func (s *taskReadObservedStore) GetTask(taskID string) (domain.Task, bool) {
	task, ok := s.StateStore.GetTask(taskID)
	s.mu.Lock()
	observation := s.observation
	s.mu.Unlock()
	if observation != nil && taskID == observation.taskID {
		observation.once.Do(func() { close(observation.seen) })
	}
	return task, ok
}

type blockingTerminalCardMessenger struct {
	*fakeMessenger
	started chan struct{}
	release <-chan struct{}
	once    sync.Once
}

type blockingTaskFinishedHandler struct {
	started chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (h *blockingTaskFinishedHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *blockingTaskFinishedHandler) Handle(ctx context.Context, record slog.Record) error {
	if record.Message != "task finished" {
		return nil
	}
	h.once.Do(func() { close(h.started) })
	select {
	case <-h.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *blockingTaskFinishedHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *blockingTaskFinishedHandler) WithGroup(string) slog.Handler { return h }

func (m *blockingTerminalCardMessenger) UpdateTaskCard(ctx context.Context, messageID string, view domain.TaskView) error {
	if isTerminal(view.Task.Status) && view.Approval == nil && view.UserInput == nil {
		m.once.Do(func() { close(m.started) })
		select {
		case <-m.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return m.fakeMessenger.UpdateTaskCard(ctx, messageID, view)
}

func lateFilePatchEvent(t *testing.T, task domain.Task, itemID, workspace string) codex.Event {
	t.Helper()
	return codex.Event{
		Kind:   codex.EventNotification,
		Method: "item/fileChange/patchUpdated",
		Params: rawJSON(t, map[string]any{
			"threadId": task.ThreadID,
			"turnId":   task.TurnID,
			"itemId":   itemID,
			"changes": []map[string]any{{
				"path": filepath.Join(workspace, itemID+".go"),
				"diff": "+package bridge",
				"kind": map[string]any{"type": "add"},
			}},
		}),
	}
}

func assertApprovalDidNotResurrectTask(t *testing.T, fixture *edgeFixture, task domain.Task, wantStatus domain.TaskStatus, updateStart int) {
	t.Helper()
	current, ok := fixture.state.GetTask(task.ID)
	if !ok || current.Status != wantStatus {
		t.Errorf("task after approval race = %+v, ok=%v; want status %s", current, ok, wantStatus)
	}
	if count := fixture.service.approvalCount(); count != 0 {
		t.Errorf("approval count after race = %d, want 0", count)
	}
	fixture.messenger.mu.Lock()
	updates := append([]domain.TaskView(nil), fixture.messenger.updates...)
	fixture.messenger.mu.Unlock()
	if updateStart > len(updates) {
		t.Fatalf("update baseline %d exceeds update count %d", updateStart, len(updates))
	}
	for index, view := range updates[updateStart:] {
		if view.Approval != nil {
			t.Errorf("update %d displayed stale approval: %+v", updateStart+index, view.Approval)
		}
	}
	last := fixture.messenger.lastUpdate()
	if last.Task.ID != task.ID || last.Task.Status != wantStatus || last.Approval != nil || last.UserInput != nil {
		t.Errorf("last task card after race = %+v; want task %s status %s without interaction", last, task.ID, wantStatus)
	}
}

func assertTerminalUpdatesRemainTerminal(t *testing.T, fixture *edgeFixture, task domain.Task, updateStart int) {
	t.Helper()
	current, ok := fixture.state.GetTask(task.ID)
	if !ok || current.Status != domain.TaskCompleted {
		t.Errorf("task after approval resolution race = %+v, ok=%v; want status %s", current, ok, domain.TaskCompleted)
	}
	fixture.messenger.mu.Lock()
	updates := append([]domain.TaskView(nil), fixture.messenger.updates...)
	fixture.messenger.mu.Unlock()
	if updateStart >= len(updates) {
		t.Fatalf("no task card updates after race baseline %d", updateStart)
	}
	for index, view := range updates[updateStart:] {
		if view.Task.ID != task.ID || view.Task.Status != domain.TaskCompleted || view.Approval != nil || view.UserInput != nil {
			t.Errorf("update %d after terminal card = %+v; want completed task without interaction", updateStart+index, view)
		}
	}
	last := updates[len(updates)-1]
	if last.Task.ID != task.ID || last.Task.Status != domain.TaskCompleted || last.Approval != nil || last.UserInput != nil {
		t.Errorf("last task card after approval resolution race = %+v; want completed task %s", last, task.ID)
	}
}

func stopTestApprovals(service *Service) {
	service.mu.Lock()
	defer service.mu.Unlock()
	for id, approval := range service.approvals {
		approval.timer.Stop()
		delete(service.approvals, id)
	}
}

func waitForRaceSignal(t *testing.T, signal <-chan struct{}, failure string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(2 * time.Second):
		t.Fatal(failure)
	}
}
