package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/codex"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	"github.com/lianyorker/codex-feishu-bridge/internal/store"
)

func TestUserInputResolutionDuringQuestionTransitionDoesNotResurrectInteraction(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "resolved-during-question-transition")
	runtime := fixture.service.runtimeForTask(task.ID)
	if runtime == nil {
		t.Fatal("task runtime is missing")
	}
	releaseSecond := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(releaseSecond)
		}
	}()
	messenger := &blockingQuestionTransitionMessenger{
		fakeMessenger: fixture.messenger,
		first:         make(chan domain.UserInputPrompt, 1),
		secondStarted: make(chan domain.UserInputPrompt, 1),
		releaseSecond: releaseSecond,
	}
	fixture.service.messenger = messenger

	probe := newApprovalProbe(t, "transition-request", codex.MethodRequestUserInput, validUserInputParams(task))
	fixture.client.events <- probe.event
	first := receiveUserInputPrompt(t, messenger.first, "first user input question was not displayed")

	runningPersisted := make(chan struct{})
	fixture.service.store = &runningUpdateObservedStore{
		StateStore: fixture.service.store,
		taskID:     task.ID,
		persisted:  runningPersisted,
	}
	var actionResult ActionResult
	var actionErr error
	actionDone := make(chan struct{})
	go func() {
		actionResult, actionErr = fixture.service.HandleCardAction(fixture.ctx, choiceAction(
			"choose-first-before-resolved", task, first, "0",
		))
		close(actionDone)
	}()
	second := receiveUserInputPrompt(t, messenger.secondStarted, "second user input card update did not start")
	if second.QuestionID == first.QuestionID || second.QuestionNumber != 2 {
		t.Fatalf("second prompt = %+v; first = %+v", second, first)
	}

	resolvedDone := make(chan struct{})
	go func() {
		fixture.service.handleServerRequestResolved(rawJSON(t, map[string]any{
			"threadId": task.ThreadID, "requestId": "transition-request",
		}))
		close(resolvedDone)
	}()
	waitForRaceSignal(t, runningPersisted, "serverRequest/resolved did not persist Running")
	if current, ok := fixture.state.GetTask(task.ID); !ok || current.Status != domain.TaskRunning {
		t.Fatalf("task during blocked resolution = %+v, ok=%v; want Running", current, ok)
	}
	if count := fixture.service.userInputCount(); count != 0 {
		t.Fatalf("user input count during blocked resolution = %d, want 0", count)
	}

	close(releaseSecond)
	released = true
	waitForRaceSignal(t, actionDone, "first choice did not finish after releasing the second card")
	waitForRaceSignal(t, resolvedDone, "serverRequest/resolved did not finish after releasing the second card")
	if actionErr != nil || actionResult.Message != "选择已失效" {
		t.Fatalf("first choice result = (%+v, %v), want 选择已失效", actionResult, actionErr)
	}
	current, ok := fixture.state.GetTask(task.ID)
	if !ok || current.Status != domain.TaskRunning {
		t.Fatalf("task after resolution = %+v, ok=%v; want Running", current, ok)
	}
	if fixture.service.userInputCount() != 0 || fixture.messenger.lastUpdate().UserInput != nil {
		t.Fatalf("resolved input survived transition: count=%d view=%+v", fixture.service.userInputCount(), fixture.messenger.lastUpdate())
	}
	assertNoInteractionRPCResponse(t, probe)

	runtime.complete(turnCompletion{status: domain.TaskCompleted})
	waitForRaceSignal(t, runtime.finished, "task finalization did not finish")
}

func TestResolvedRequestIdentityIsScopedByThreadAndConsumedOnce(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := state.Close(); err != nil {
			t.Errorf("store.Close() error = %v", err)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	messenger := &fakeMessenger{}
	service, err := NewService(ctx, cfg, state, newEdgeCodex(), messenger, nil)
	if err != nil {
		t.Fatal(err)
	}

	taskA, runtimeA := saveInteractionTask(t, service, state, cfg.DefaultWorkspace, "A")
	taskB, runtimeB := saveInteractionTask(t, service, state, cfg.DefaultWorkspace, "B")
	service.handleServerRequestResolved(rawJSON(t, map[string]any{
		"threadId": taskA.ThreadID, "requestId": 1,
	}))

	threadB := newNumericUserInputProbe(t, "thread-b-same-id", taskB)
	service.handleServerRequest(runtimeB, threadB.event.Request)
	promptB := requireCurrentUserInput(t, service, taskB.ID)
	result, err := service.HandleCardAction(ctx, choiceAction("thread-b-choice", taskB, promptB, "0"))
	if err != nil || result.Message != "已提交选择" {
		t.Fatalf("thread B choice = (%+v, %v)", result, err)
	}
	assertSingleAnswer(t, probeUserInputAnswers(t, threadB), "scope", "当前文件")

	firstLateA := newNumericUserInputProbe(t, "thread-a-first-late", taskA)
	service.handleServerRequest(runtimeA, firstLateA.event.Request)
	if prompt := service.currentUserInputPrompt(taskA.ID); prompt != nil {
		t.Fatalf("first late thread A request was displayed: %+v", prompt)
	}
	assertNoInteractionRPCResponse(t, firstLateA)

	secondLateA := newNumericUserInputProbe(t, "thread-a-second-late", taskA)
	service.handleServerRequest(runtimeA, secondLateA.event.Request)
	promptA := requireCurrentUserInput(t, service, taskA.ID)
	result, err = service.HandleCardAction(ctx, choiceAction("thread-a-second-choice", taskA, promptA, "1"))
	if err != nil || result.Message != "已提交选择" {
		t.Fatalf("second thread A choice = (%+v, %v)", result, err)
	}
	assertSingleAnswer(t, probeUserInputAnswers(t, secondLateA), "scope", "整个模块")
	if count := service.userInputCount(); count != 0 {
		t.Fatalf("user input count = %d, want 0", count)
	}
}

func TestResolvedApprovalDuringFailedResponseDoesNotResurrectInteraction(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "resolved-during-failed-approval-response")
	runtime := fixture.service.runtimeForTask(task.ID)
	if runtime == nil {
		t.Fatal("task runtime is missing")
	}
	const itemID = "failed-approval-response-item"
	fixture.service.handleCodexEvent(lateFilePatchEvent(t, task, itemID, fixture.workspace))
	probe := newBlockingFailApprovalProbe(t, "failed-approval-response-request", codex.MethodFileApproval, map[string]any{
		"threadId": task.ThreadID, "turnId": task.TurnID, "itemId": itemID, "grantRoot": fixture.workspace,
	})
	defer probe.transport.releaseResponse()
	fixture.service.handleServerRequest(runtime, probe.event.Request)
	approval := requireCurrentApproval(t, fixture.service, task.ID)

	var actionResult ActionResult
	var actionErr error
	actionDone := make(chan struct{})
	go func() {
		actionResult, actionErr = fixture.service.HandleCardAction(fixture.ctx, CardAction{
			EventID: "failed-approval-response-action", ChatID: task.ChatID, MessageID: task.CardMessageID,
			OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: approval.ID, Action: "approve",
		})
		close(actionDone)
	}()
	waitForRaceSignal(t, probe.transport.started, "approval response did not enter the blocked transport")
	fixture.service.mu.Lock()
	entry := fixture.service.approvals[approval.ID]
	responding := entry != nil && entry.responding
	fixture.service.mu.Unlock()
	if !responding {
		t.Fatal("approval was not marked responding before serverRequest/resolved")
	}

	fixture.service.handleServerRequestResolved(rawJSON(t, map[string]any{
		"threadId": task.ThreadID, "requestId": "failed-approval-response-request",
	}))
	if count := fixture.service.approvalCount(); count != 0 {
		t.Fatalf("approval count while response is blocked = %d, want 0", count)
	}
	if current, ok := fixture.state.GetTask(task.ID); !ok || current.Status != domain.TaskRunning {
		t.Fatalf("task after serverRequest/resolved = %+v, ok=%v; want Running", current, ok)
	}

	probe.transport.releaseResponse()
	waitForRaceSignal(t, actionDone, "failed approval response did not return after release")
	if !errors.Is(actionErr, errInjectedApprovalResponse) || actionResult.Message != "" {
		t.Fatalf("HandleCardAction() = (%+v, %v), want injected response failure", actionResult, actionErr)
	}
	if count := fixture.service.approvalCount(); count != 0 {
		t.Fatalf("approval count after failed response = %d, want 0", count)
	}
	stale, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "failed-approval-response-stale-action", ChatID: task.ChatID, MessageID: task.CardMessageID,
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: approval.ID, Action: "approve",
	})
	if err != nil || stale.Message != "审批已失效" {
		t.Fatalf("stale approval action = (%+v, %v), want 审批已失效", stale, err)
	}
	if current, ok := fixture.state.GetTask(task.ID); !ok || current.Status != domain.TaskRunning {
		t.Fatalf("task after stale approval action = %+v, ok=%v; want Running", current, ok)
	}

	runtime.complete(turnCompletion{status: domain.TaskCompleted})
	waitForRaceSignal(t, runtime.finished, "task finalization did not finish")
}

func TestSetTaskRunningStaleSnapshotAfterRuntimeRemovalCannotOverwriteTerminalCard(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "running-snapshot-after-runtime-removal")
	runtime := fixture.service.runtimeForTask(task.ID)
	if runtime == nil {
		t.Fatal("task runtime is missing")
	}
	runningSnapshotRead := make(chan struct{})
	releaseRunningSnapshot := make(chan struct{})
	runningSnapshotResumed := make(chan struct{})
	released := false
	defer func() {
		if !released {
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
	updatesBeforeRace := fixture.messenger.updateCount()

	runningDone := make(chan struct{})
	go func() {
		fixture.service.setTaskRunning(task.ID)
		close(runningDone)
	}()
	waitForRaceSignal(t, runningSnapshotRead, "setTaskRunning did not read the Running snapshot")
	runtime.complete(turnCompletion{status: domain.TaskCompleted})
	waitForRaceSignal(t, runtime.finished, "task finalization did not finish while Running snapshot was blocked")
	if current := fixture.service.runtimeForTask(task.ID); current != nil {
		t.Fatalf("task runtime remained registered after finalization: %p", current)
	}
	if current, ok := fixture.state.GetTask(task.ID); !ok || current.Status != domain.TaskCompleted {
		t.Fatalf("task before releasing stale Running snapshot = %+v, ok=%v; want Completed", current, ok)
	}

	close(releaseRunningSnapshot)
	released = true
	waitForRaceSignal(t, runningSnapshotResumed, "stale Running snapshot was not released")
	waitForRaceSignal(t, runningDone, "setTaskRunning did not finish after runtime removal")
	assertTerminalUpdatesRemainTerminal(t, fixture, task, updatesBeforeRace)
}

func TestTerminalStoreInvalidatesInteractionsBeforeFinalizerCleanup(t *testing.T) {
	t.Run("approval", func(t *testing.T) {
		fixture := newEdgeFixture(t, time.Minute)
		task := fixture.startTask(t, "terminal-approval-click")
		runtime := fixture.service.runtimeForTask(task.ID)
		if runtime == nil {
			t.Fatal("task runtime is missing")
		}
		itemID := "terminal-approval-item"
		fixture.service.handleCodexEvent(lateFilePatchEvent(t, task, itemID, fixture.workspace))
		probe := newApprovalProbe(t, "terminal-approval-request", codex.MethodFileApproval, map[string]any{
			"threadId": task.ThreadID, "turnId": task.TurnID, "itemId": itemID, "grantRoot": fixture.workspace,
		})
		fixture.service.handleServerRequest(runtime, probe.event.Request)
		approval := requireCurrentApproval(t, fixture.service, task.ID)

		release, terminalStarted := blockTerminalCardUpdate(fixture)
		released := false
		defer func() {
			if !released {
				close(release)
			}
		}()
		runtime.complete(turnCompletion{status: domain.TaskCompleted})
		waitForRaceSignal(t, terminalStarted, "terminal approval card update did not start")
		assertTerminalTaskWithPendingInteraction(t, fixture, task.ID, true)

		result, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
			EventID: "terminal-old-approval", ChatID: task.ChatID, MessageID: task.CardMessageID,
			OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: approval.ID, Action: "approve",
		})
		if err != nil || result.Message != "审批已失效" {
			t.Fatalf("terminal approval click = (%+v, %v)", result, err)
		}
		assertNoInteractionRPCResponse(t, probe)

		close(release)
		released = true
		waitForRaceSignal(t, runtime.finished, "approval task finalization did not finish")
		if decision := probe.decision(t); decision != "cancel" {
			t.Fatalf("terminal approval decision = %q, want cancel", decision)
		}
	})

	t.Run("choice", func(t *testing.T) {
		fixture := newEdgeFixture(t, time.Minute)
		task := fixture.startTask(t, "terminal-choice-click")
		runtime := fixture.service.runtimeForTask(task.ID)
		if runtime == nil {
			t.Fatal("task runtime is missing")
		}
		probe := newApprovalProbe(t, "terminal-choice-request", codex.MethodRequestUserInput, oneQuestionUserInputParams(task))
		fixture.service.handleServerRequest(runtime, probe.event.Request)
		prompt := requireCurrentUserInput(t, fixture.service, task.ID)

		release, terminalStarted := blockTerminalCardUpdate(fixture)
		released := false
		defer func() {
			if !released {
				close(release)
			}
		}()
		runtime.complete(turnCompletion{status: domain.TaskCompleted})
		waitForRaceSignal(t, terminalStarted, "terminal choice card update did not start")
		assertTerminalTaskWithPendingInteraction(t, fixture, task.ID, false)

		result, err := fixture.service.HandleCardAction(fixture.ctx, choiceAction("terminal-old-choice", task, prompt, "0"))
		if err != nil || result.Message != "选择已失效" {
			t.Fatalf("terminal choice click = (%+v, %v)", result, err)
		}
		assertNoInteractionRPCResponse(t, probe)

		close(release)
		released = true
		waitForRaceSignal(t, runtime.finished, "choice task finalization did not finish")
		if answers := probeUserInputAnswers(t, probe); len(answers) != 0 {
			t.Fatalf("terminal choice answers = %+v, want empty", answers)
		}
	})
}

func TestEmptyFileChangesNeverCreateApprovablePatch(t *testing.T) {
	for _, test := range []struct {
		name    string
		changes func(string) []map[string]any
	}{
		{
			name: "single empty diff",
			changes: func(workspace string) []map[string]any {
				return []map[string]any{{"path": filepath.Join(workspace, "empty.go"), "diff": " \n", "kind": "update"}}
			},
		},
		{
			name: "mixed valid and empty diff",
			changes: func(workspace string) []map[string]any {
				return []map[string]any{
					{"path": filepath.Join(workspace, "valid.go"), "diff": "+package bridge", "kind": "add"},
					{"path": filepath.Join(workspace, "empty.go"), "diff": "", "kind": "update"},
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := testConfig(t)
			workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
			if !ok {
				t.Fatal("default workspace is not configured")
			}
			const itemID = "empty-diff-item"
			runtime := &taskRuntime{
				patches:    map[string]string{itemID: "stale approvable patch"},
				patchPaths: map[string][]string{itemID: {filepath.Join(workspace, "stale.go")}},
			}
			service := &Service{cfg: cfg}
			service.cacheFileChange(runtime, rawJSON(t, map[string]any{
				"threadId": "thread", "turnId": "turn", "itemId": itemID, "changes": test.changes(workspace),
			}), false)
			runtime.mu.Lock()
			_, hasPatch := runtime.patches[itemID]
			_, hasPaths := runtime.patchPaths[itemID]
			runtime.mu.Unlock()
			if hasPatch || hasPaths {
				t.Fatalf("empty diff retained approvable cache: patch=%t paths=%t", hasPatch, hasPaths)
			}
			request := &codex.ServerRequest{Method: codex.MethodFileApproval, Params: rawJSON(t, map[string]any{
				"itemId": itemID, "grantRoot": workspace,
			})}
			allowed, reason := service.approvalAllowed(domain.Task{Workspace: cfg.DefaultWorkspace}, runtime, request)
			if allowed || reason != "file approval has no visible patch" {
				t.Fatalf("approvalAllowed() = %t, %q", allowed, reason)
			}
		})
	}

	t.Run("legacy empty body", func(t *testing.T) {
		cfg := testConfig(t)
		workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
		if !ok {
			t.Fatal("default workspace is not configured")
		}
		request := &codex.ServerRequest{Method: codex.MethodLegacyFileApproval, Params: rawJSON(t, map[string]any{
			"callId": "legacy-empty", "fileChanges": map[string]any{
				filepath.Join(workspace, "empty.go"): map[string]any{"type": "update", "content": " \n", "unified_diff": ""},
			},
		})}
		service := &Service{cfg: cfg}
		allowed, reason := service.approvalAllowed(domain.Task{Workspace: cfg.DefaultWorkspace}, &taskRuntime{}, request)
		if allowed || reason != "file approval has no visible patch" {
			t.Fatalf("legacy approvalAllowed() = %t, %q", allowed, reason)
		}
	})
}

type blockingQuestionTransitionMessenger struct {
	*fakeMessenger
	first         chan domain.UserInputPrompt
	secondStarted chan domain.UserInputPrompt
	releaseSecond <-chan struct{}
	firstOnce     sync.Once
	secondOnce    sync.Once
}

var errInjectedApprovalResponse = errors.New("injected approval response failure")

type blockingFailApprovalProbe struct {
	event     codex.Event
	transport *blockingFailApprovalTransport
}

type blockingFailApprovalTransport struct {
	*approvalTransport
	started     chan struct{}
	release     chan struct{}
	startedOnce sync.Once
	releaseOnce sync.Once
}

func newBlockingFailApprovalProbe(t *testing.T, id, method string, params any) *blockingFailApprovalProbe {
	t.Helper()
	transport := &blockingFailApprovalTransport{
		approvalTransport: newApprovalTransport(),
		started:           make(chan struct{}),
		release:           make(chan struct{}),
	}
	client := codex.NewClient(transport, codex.Options{})
	if err := transport.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		t.Fatal(err)
	}
	var event codex.Event
	select {
	case event = <-client.Events():
		if event.Kind != codex.EventServerRequest || event.Request == nil {
			t.Fatalf("approval event = %+v", event)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("approval request was not decoded")
	}
	t.Cleanup(func() {
		transport.releaseResponse()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := client.Close(ctx); err != nil {
			t.Errorf("codex client Close() error = %v", err)
		}
	})
	return &blockingFailApprovalProbe{event: event, transport: transport}
}

func (t *blockingFailApprovalTransport) Write([]byte) (int, error) {
	t.startedOnce.Do(func() { close(t.started) })
	select {
	case <-t.release:
		return 0, errInjectedApprovalResponse
	case <-t.done:
		return 0, io.ErrClosedPipe
	}
}

func (t *blockingFailApprovalTransport) releaseResponse() {
	t.releaseOnce.Do(func() { close(t.release) })
}

func (m *blockingQuestionTransitionMessenger) UpdateTaskCard(ctx context.Context, messageID string, view domain.TaskView) error {
	if view.UserInput == nil {
		return m.fakeMessenger.UpdateTaskCard(ctx, messageID, view)
	}
	prompt := *view.UserInput
	if prompt.QuestionNumber == 1 {
		if err := m.fakeMessenger.UpdateTaskCard(ctx, messageID, view); err != nil {
			return err
		}
		m.firstOnce.Do(func() { m.first <- prompt })
		return nil
	}
	if prompt.QuestionNumber == 2 {
		m.secondOnce.Do(func() { m.secondStarted <- prompt })
		select {
		case <-m.releaseSecond:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return m.fakeMessenger.UpdateTaskCard(ctx, messageID, view)
}

type runningUpdateObservedStore struct {
	StateStore
	taskID    string
	persisted chan struct{}
	once      sync.Once
}

func (s *runningUpdateObservedStore) UpdateTask(taskID string, update func(*domain.Task) error) error {
	if err := s.StateStore.UpdateTask(taskID, update); err != nil {
		return err
	}
	if taskID == s.taskID {
		if task, ok := s.StateStore.GetTask(taskID); ok && task.Status == domain.TaskRunning {
			s.once.Do(func() { close(s.persisted) })
		}
	}
	return nil
}

func saveInteractionTask(t *testing.T, service *Service, state StateStore, workspace, suffix string) (domain.Task, *taskRuntime) {
	t.Helper()
	now := time.Now()
	task := domain.Task{
		ID: "task-" + suffix, ChatID: "chat-" + suffix, RequesterOpenID: "ou_allowed",
		Workspace: workspace, Prompt: "interaction", ThreadID: "thread-" + suffix, TurnID: "turn-" + suffix,
		CardMessageID: "card-" + suffix, Status: domain.TaskRunning, CreatedAt: now, UpdatedAt: now,
	}
	if err := state.SaveTask(task); err != nil {
		t.Fatal(err)
	}
	runtime := &taskRuntime{
		taskID: task.ID, threadID: task.ThreadID, turnID: task.TurnID,
		patches: make(map[string]string), patchPaths: make(map[string][]string),
	}
	service.mu.Lock()
	service.runtimes[task.ID] = runtime
	service.byThread[task.ThreadID] = task.ID
	service.byTurn[task.TurnID] = task.ID
	service.mu.Unlock()
	return task, runtime
}

func newNumericUserInputProbe(t *testing.T, name string, task domain.Task) *approvalProbe {
	t.Helper()
	probe := newApprovalProbe(t, name, codex.MethodRequestUserInput, oneQuestionUserInputParams(task))
	probe.event.Request.ID = json.RawMessage("1")
	return probe
}

func requireCurrentUserInput(t *testing.T, service *Service, taskID string) domain.UserInputPrompt {
	t.Helper()
	prompt := service.currentUserInputPrompt(taskID)
	if prompt == nil {
		t.Fatalf("task %s has no active user input", taskID)
	}
	return *prompt
}

func requireCurrentApproval(t *testing.T, service *Service, taskID string) domain.Approval {
	t.Helper()
	service.mu.Lock()
	defer service.mu.Unlock()
	for _, entry := range service.approvals {
		if entry.approval.TaskID == taskID {
			return entry.approval
		}
	}
	t.Fatalf("task %s has no active approval", taskID)
	return domain.Approval{}
}

func blockTerminalCardUpdate(fixture *edgeFixture) (chan struct{}, chan struct{}) {
	release := make(chan struct{})
	started := make(chan struct{})
	fixture.service.messenger = &blockingTerminalCardMessenger{
		fakeMessenger: fixture.messenger,
		started:       started,
		release:       release,
	}
	return release, started
}

func assertTerminalTaskWithPendingInteraction(t *testing.T, fixture *edgeFixture, taskID string, approval bool) {
	t.Helper()
	task, ok := fixture.state.GetTask(taskID)
	if !ok || !isTerminal(task.Status) {
		t.Fatalf("task before interaction click = %+v, ok=%v; want terminal", task, ok)
	}
	if approval {
		if fixture.service.approvalCount() != 1 {
			t.Fatalf("approval was cleared before terminal click window")
		}
		return
	}
	if fixture.service.userInputCount() != 1 {
		t.Fatalf("user input was cleared before terminal click window")
	}
}

func receiveUserInputPrompt(t *testing.T, prompts <-chan domain.UserInputPrompt, failure string) domain.UserInputPrompt {
	t.Helper()
	select {
	case prompt := <-prompts:
		return prompt
	case <-time.After(2 * time.Second):
		t.Fatal(failure)
		return domain.UserInputPrompt{}
	}
}

func assertNoInteractionRPCResponse(t *testing.T, probe *approvalProbe) {
	t.Helper()
	select {
	case response := <-probe.transport.responses:
		t.Fatalf("unexpected interaction RPC response: %s", response)
	default:
	}
}
