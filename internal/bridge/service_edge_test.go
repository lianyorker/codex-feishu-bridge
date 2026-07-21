package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

func TestServiceNewMessageInterruptsActiveTask(t *testing.T) {
	fixture := newEdgeFixture(t, 0)
	first := fixture.startTask(t, "first-event")
	done := make(chan error, 1)
	go func() {
		done <- fixture.service.HandleMessage(fixture.ctx, Message{
			EventID: "second-event", MessageID: "second-message", ChatID: "chat-1",
			SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "second task",
		})
	}()

	select {
	case interrupted := <-fixture.client.interrupts:
		if interrupted.threadID != first.ThreadID || interrupted.turnID != first.TurnID {
			t.Fatalf("InterruptTurn() = %+v, want thread=%q turn=%q", interrupted, first.ThreadID, first.TurnID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("InterruptTurn() was not called")
	}
	fixture.client.events <- codex.Event{
		Kind:   codex.EventNotification,
		Method: "turn/completed",
		Params: rawJSON(t, map[string]any{
			"threadId": first.ThreadID,
			"turnId":   first.TurnID,
			"turn":     map[string]any{"id": first.TurnID, "status": "interrupted"},
		}),
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("HandleMessage() error = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("replacement message was not handled")
	}

	secondID := stableID("task", "second-event")
	var second domain.Task
	waitFor(t, func() bool {
		firstCurrent, firstOK := fixture.state.GetTask(first.ID)
		secondCurrent, secondOK := fixture.state.GetTask(secondID)
		if !firstOK || !secondOK || firstCurrent.Status != domain.TaskCanceled || secondCurrent.Status != domain.TaskRunning || secondCurrent.TurnID == "" {
			return false
		}
		second = secondCurrent
		return true
	})
	if got := fixture.client.turnStartCount(); got != 2 {
		t.Fatalf("TurnStart() calls = %d, want 2", got)
	}
	if got := fixture.messenger.sentCount(); got != 2 {
		t.Fatalf("task cards sent = %d, want 2", got)
	}
	if replies := messengerReplies(fixture.messenger); len(replies) != 1 || !strings.Contains(replies[0], "已中断当前任务") {
		t.Fatalf("replacement replies = %#v", replies)
	}

	fixture.client.events <- codex.Event{
		Kind:   codex.EventNotification,
		Method: "turn/completed",
		Params: rawJSON(t, map[string]any{
			"threadId": second.ThreadID,
			"turnId":   second.TurnID,
			"turn":     map[string]any{"id": second.TurnID, "status": "completed"},
		}),
	}
	waitFor(t, func() bool {
		current, ok := fixture.state.GetTask(second.ID)
		return ok && current.Status == domain.TaskCompleted
	})
}

func TestServiceApprovalActions(t *testing.T) {
	tests := []struct {
		name         string
		action       string
		wantMessage  string
		wantDecision string
	}{
		{name: "accept", action: "approve", wantMessage: "已批准", wantDecision: "accept"},
		{name: "decline", action: "reject", wantMessage: "已拒绝", wantDecision: "decline"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newEdgeFixture(t, time.Minute)
			task := fixture.startTask(t, "approval-action-"+test.name)
			probe := fixture.sendSafeFileApproval(t, task, "request-"+test.name)
			approval := waitForApproval(t, fixture.messenger, task.ID)

			result, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
				EventID: "action-" + test.name, ChatID: task.ChatID, OperatorOpenID: task.RequesterOpenID,
				MessageID: task.CardMessageID, TaskID: task.ID, ApprovalID: approval.ID, Action: test.action,
			})
			if err != nil {
				t.Fatalf("HandleCardAction() error = %v", err)
			}
			if result.Message != test.wantMessage {
				t.Fatalf("HandleCardAction().Message = %q, want %q", result.Message, test.wantMessage)
			}
			if got := probe.decision(t); got != test.wantDecision {
				t.Fatalf("approval decision = %q, want %q", got, test.wantDecision)
			}
			waitFor(t, func() bool {
				current, ok := fixture.state.GetTask(task.ID)
				return ok && current.Status == domain.TaskRunning && fixture.service.approvalCount() == 0
			})

			fixture.completeTask(t, domain.TaskCompleted)
		})
	}
}

func TestServiceApprovalActionIsBoundToOriginalChatAndCard(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "approval-card-binding")
	probe := fixture.sendSafeFileApproval(t, task, "request-card-binding")
	approval := waitForApproval(t, fixture.messenger, task.ID)

	invalidActions := []CardAction{
		{
			EventID: "wrong-chat-action", ChatID: "other-chat", MessageID: task.CardMessageID,
			OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: approval.ID, Action: "approve",
		},
		{
			EventID: "wrong-card-action", ChatID: task.ChatID, MessageID: "other-card",
			OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: approval.ID, Action: "approve",
		},
	}
	for _, action := range invalidActions {
		result, err := fixture.service.HandleCardAction(fixture.ctx, action)
		if err != nil {
			t.Fatalf("HandleCardAction(%s) error = %v", action.EventID, err)
		}
		if result.Message != "审批已失效" {
			t.Fatalf("HandleCardAction(%s).Message = %q", action.EventID, result.Message)
		}
	}
	if got := fixture.service.approvalCount(); got != 1 {
		t.Fatalf("invalid actions removed approval: count=%d", got)
	}
	if got := len(probe.transport.responses); got != 0 {
		t.Fatalf("invalid actions produced %d approval response(s)", got)
	}

	result, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "valid-card-action", ChatID: task.ChatID, MessageID: task.CardMessageID,
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: approval.ID, Action: "approve",
	})
	if err != nil || result.Message != "已批准" {
		t.Fatalf("valid HandleCardAction() = (%+v, %v)", result, err)
	}
	if got := probe.decision(t); got != "accept" {
		t.Fatalf("valid approval decision = %q", got)
	}
	fixture.completeTask(t, domain.TaskCompleted)
}

func TestServiceLegacyFileApprovalWithoutRouteUsesOnlyActiveTask(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "legacy-approval-without-route")
	patchPath := filepath.Join(fixture.workspace, "legacy.go")
	probe := newApprovalProbe(t, "legacy-request", codex.MethodLegacyFileApproval, map[string]any{
		"callId": "legacy-call",
		"fileChanges": map[string]any{
			patchPath: map[string]any{
				"type":         "add",
				"unified_diff": "+package bridge",
			},
		},
	})
	fixture.client.events <- probe.event
	approval := waitForApproval(t, fixture.messenger, task.ID)

	result, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "legacy-action", ChatID: task.ChatID, OperatorOpenID: task.RequesterOpenID,
		MessageID: task.CardMessageID, TaskID: task.ID, ApprovalID: approval.ID, Action: "approve",
	})
	if err != nil {
		t.Fatalf("HandleCardAction() error = %v", err)
	}
	if result.Message != "已批准" {
		t.Fatalf("HandleCardAction().Message = %q, want 已批准", result.Message)
	}
	if got := probe.decision(t); got != "approved" {
		t.Fatalf("legacy approval decision = %q, want approved", got)
	}

	fixture.completeTask(t, domain.TaskCompleted)
}

func TestServiceApprovalFallbackRequiresRouteLessLegacyFileRequest(t *testing.T) {
	runtime := &taskRuntime{taskID: "task-1"}
	service := &Service{runtimes: map[string]*taskRuntime{"task-1": runtime}}

	tests := []struct {
		name    string
		method  string
		params  map[string]any
		wantNil bool
	}{
		{
			name:   "route-less legacy file approval",
			method: codex.MethodLegacyFileApproval,
			params: map[string]any{"callId": "call-1"},
		},
		{
			name:    "legacy request with unknown explicit route",
			method:  codex.MethodLegacyFileApproval,
			params:  map[string]any{"callId": "call-2", "conversationId": "unknown-thread"},
			wantNil: true,
		},
		{
			name:    "route-less v2 file approval",
			method:  codex.MethodFileApproval,
			params:  map[string]any{"itemId": "item-1"},
			wantNil: true,
		},
		{
			name:    "route-less command approval",
			method:  codex.MethodLegacyCommandApproval,
			params:  map[string]any{"callId": "call-3"},
			wantNil: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := &codex.ServerRequest{Method: test.method, Params: rawJSON(t, test.params)}
			got := service.runtimeForServerRequest(request)
			if test.wantNil && got != nil {
				t.Fatalf("runtimeForServerRequest() = %p, want nil", got)
			}
			if !test.wantNil && got != runtime {
				t.Fatalf("runtimeForServerRequest() = %p, want %p", got, runtime)
			}
		})
	}

	service.runtimes["task-2"] = &taskRuntime{taskID: "task-2"}
	request := &codex.ServerRequest{
		Method: codex.MethodLegacyFileApproval,
		Params: rawJSON(t, map[string]any{"callId": "call-concurrent"}),
	}
	if got := service.runtimeForServerRequest(request); got != nil {
		t.Fatalf("concurrent runtimeForServerRequest() = %p, want nil", got)
	}
}

func TestServiceApprovalTimeoutDeclinesAndResumesTask(t *testing.T) {
	fixture := newEdgeFixture(t, 100*time.Millisecond)
	task := fixture.startTask(t, "approval-timeout")
	probe := fixture.sendSafeFileApproval(t, task, "request-timeout")
	_ = waitForApproval(t, fixture.messenger, task.ID)

	if got := probe.decision(t); got != "decline" {
		t.Fatalf("timed-out approval decision = %q, want decline", got)
	}
	waitFor(t, func() bool {
		current, ok := fixture.state.GetTask(task.ID)
		return ok && current.Status == domain.TaskRunning && fixture.service.approvalCount() == 0
	})
	if view := fixture.messenger.lastUpdate(); view.Approval != nil {
		t.Fatalf("expired approval remained on card: %+v", view.Approval)
	}

	fixture.completeTask(t, domain.TaskCompleted)
}

func TestServiceApprovalActionRacesTimeoutWithOneResponse(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "approval-race")
	probe := fixture.sendSafeFileApproval(t, task, "request-race")
	approval := waitForApproval(t, fixture.messenger, task.ID)

	fixture.service.mu.Lock()
	entry := fixture.service.approvals[approval.ID]
	if entry == nil {
		fixture.service.mu.Unlock()
		t.Fatal("approval runtime was not registered")
	}
	entry.timer.Stop()
	fixture.service.mu.Unlock()

	start := make(chan struct{})
	actionCh := make(chan struct {
		result ActionResult
		err    error
	}, 1)
	expired := make(chan struct{})
	go func() {
		<-start
		result, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
			EventID: "race-action", ChatID: task.ChatID, OperatorOpenID: task.RequesterOpenID,
			MessageID: task.CardMessageID, TaskID: task.ID, ApprovalID: approval.ID, Action: "approve",
		})
		actionCh <- struct {
			result ActionResult
			err    error
		}{result: result, err: err}
	}()
	go func() {
		<-start
		fixture.service.expireApproval(approval.ID)
		close(expired)
	}()
	close(start)
	action := <-actionCh
	<-expired
	if action.err != nil {
		t.Fatalf("HandleCardAction() error = %v", action.err)
	}
	if action.result.Message != "已批准" && action.result.Message != "审批正在处理" && action.result.Message != "审批已失效" {
		t.Fatalf("race action result = %q", action.result.Message)
	}
	decision := probe.decision(t)
	if decision != "accept" && decision != "decline" {
		t.Fatalf("race approval decision = %q", decision)
	}
	if action.result.Message == "已批准" && decision != "accept" {
		t.Fatalf("approved action produced decision %q", decision)
	}
	if got := len(probe.transport.responses); got != 0 {
		t.Fatalf("approval race produced %d extra response(s)", got)
	}
	waitFor(t, func() bool {
		current, ok := fixture.state.GetTask(task.ID)
		return ok && current.Status == domain.TaskRunning && fixture.service.approvalCount() == 0
	})

	fixture.completeTask(t, domain.TaskCompleted)
}

func TestServiceDeclinesCommandOutsideWorkspace(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "command-outside-workspace")
	probe := newApprovalProbe(t, "command-outside-workspace-request", codex.MethodCommandApproval, map[string]any{
		"threadId": task.ThreadID,
		"turnId":   task.TurnID,
		"command":  "whoami",
		"cwd":      t.TempDir(),
	})
	fixture.client.events <- probe.event

	if got := probe.decision(t); got != "decline" {
		t.Fatalf("outside-workspace command decision = %q, want decline", got)
	}
	if got := fixture.service.approvalCount(); got != 0 {
		t.Fatalf("outside-workspace command created %d pending approval(s)", got)
	}
	if view := fixture.messenger.lastUpdate(); view.Approval != nil {
		t.Fatalf("outside-workspace command was shown as approvable: %+v", view.Approval)
	}

	fixture.completeTask(t, domain.TaskCompleted)
}

func TestServiceCommandApprovalRequiresOriginalRequester(t *testing.T) {
	fixture := newGroupEdgeFixture(t, time.Minute)
	if err := fixture.service.HandleMessage(fixture.ctx, Message{
		EventID: "manual-command-task", MessageID: "manual-command-message", ChatID: "group-chat-1",
		SenderOpenID: "ou_allowed", ChatType: "group", Text: "run command", Mentioned: true,
	}); err != nil {
		t.Fatalf("HandleMessage(group task) error = %v", err)
	}
	var task domain.Task
	waitFor(t, func() bool {
		tasks := fixture.state.ListTasks()
		if len(tasks) != 1 || tasks[0].TurnID == "" || tasks[0].Status != domain.TaskRunning {
			return false
		}
		task = tasks[0]
		return true
	})
	probe := newApprovalProbe(t, "manual-command-request", codex.MethodCommandApproval, map[string]any{
		"threadId": task.ThreadID,
		"turnId":   task.TurnID,
		"itemId":   "command-item",
		"command":  "go test ./...",
		"cwd":      fixture.workspace,
	})
	fixture.client.events <- probe.event
	approval := waitForApproval(t, fixture.messenger, task.ID)
	if approval.Kind != domain.ApprovalCommand || approval.RequesterOpenID != task.RequesterOpenID {
		t.Fatalf("command approval is not bound to requester: %+v", approval)
	}
	if !strings.Contains(approval.Detail, "go test ./...") || !strings.Contains(approval.Detail, fixture.workspace) {
		t.Fatalf("command approval detail = %q", approval.Detail)
	}
	select {
	case response := <-probe.transport.responses:
		t.Fatalf("command was approved before user action: %s", response)
	default:
	}

	result, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "other-user-command-approval", ChatID: task.ChatID, MessageID: task.CardMessageID,
		OperatorOpenID: "ou_other", TaskID: task.ID, ApprovalID: approval.ID, Action: "approve",
	})
	if err != nil || result.Message != "只有任务发起人可以审批" {
		t.Fatalf("other-user command approval = (%+v, %v)", result, err)
	}
	if got := fixture.service.approvalCount(); got != 1 {
		t.Fatalf("other user removed command approval: count=%d", got)
	}
	select {
	case response := <-probe.transport.responses:
		t.Fatalf("other user produced approval response: %s", response)
	default:
	}

	result, err = fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "requester-command-approval", ChatID: task.ChatID, MessageID: task.CardMessageID,
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: approval.ID, Action: "approve",
	})
	if err != nil || result.Message != "已批准" {
		t.Fatalf("requester command approval = (%+v, %v)", result, err)
	}
	if got := probe.decision(t); got != "accept" {
		t.Fatalf("command approval decision = %q, want accept", got)
	}

	fixture.completeTask(t, domain.TaskCompleted)
}

func TestServiceDeclinesCommandApprovalWithAdditionalAccess(t *testing.T) {
	tests := []struct {
		name  string
		field string
		value any
	}{
		{name: "additional permissions", field: "additionalPermissions", value: map[string]any{"fileSystem": "write"}},
		{name: "network approval", field: "networkApprovalContext", value: map[string]any{"host": "example.com", "protocol": "https"}},
		{name: "policy amendment", field: "proposedExecpolicyAmendment", value: []string{"allow"}},
		{name: "unknown permission", field: "futurePermissionGrant", value: map[string]any{"scope": "host"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newEdgeFixture(t, time.Minute)
			task := fixture.startTask(t, "extra-command-access-"+strings.ReplaceAll(test.name, " ", "-"))
			params := map[string]any{
				"threadId": task.ThreadID, "turnId": task.TurnID, "itemId": "command-item",
				"command": "go test ./...", "cwd": fixture.workspace, test.field: test.value,
			}
			probe := newApprovalProbe(t, "extra-command-access-request", codex.MethodCommandApproval, params)
			fixture.client.events <- probe.event

			if got := probe.decision(t); got != "decline" {
				t.Fatalf("command approval decision = %q, want decline", got)
			}
			if got := fixture.service.approvalCount(); got != 0 {
				t.Fatalf("extra access created %d pending approval(s)", got)
			}
			if view := fixture.messenger.lastUpdate(); view.Approval != nil {
				t.Fatalf("extra access was shown as approvable: %+v", view.Approval)
			}

			fixture.completeTask(t, domain.TaskCompleted)
		})
	}
}

func TestServiceDeclinesUnsafeFileApprovals(t *testing.T) {
	t.Run("blind approval", func(t *testing.T) {
		fixture := newEdgeFixture(t, time.Minute)
		task := fixture.startTask(t, "blind-file-approval")
		probe := newApprovalProbe(t, "blind-file-request", codex.MethodFileApproval, map[string]any{
			"threadId":  task.ThreadID,
			"turnId":    task.TurnID,
			"itemId":    "file-item-blind",
			"grantRoot": fixture.workspace,
		})
		fixture.client.events <- probe.event

		if got := probe.decision(t); got != "decline" {
			t.Fatalf("blind file approval decision = %q, want decline", got)
		}
		if got := fixture.service.approvalCount(); got != 0 {
			t.Fatalf("blind file approval created %d pending approval(s)", got)
		}
		if view := fixture.messenger.lastUpdate(); view.Approval != nil {
			t.Fatalf("blind file approval was shown to the user: %+v", view.Approval)
		}

		fixture.completeTask(t, domain.TaskCompleted)
	})

	t.Run("patch outside workspace", func(t *testing.T) {
		fixture := newEdgeFixture(t, time.Minute)
		task := fixture.startTask(t, "outside-file-approval")
		outsidePath := filepath.Join(t.TempDir(), "outside.go")
		fixture.client.events <- codex.Event{
			Kind:   codex.EventNotification,
			Method: "item/fileChange/patchUpdated",
			Params: rawJSON(t, map[string]any{
				"threadId": task.ThreadID,
				"turnId":   task.TurnID,
				"itemId":   "file-item-outside",
				"changes": []map[string]any{{
					"path": outsidePath,
					"diff": "+package outside",
					"kind": map[string]any{"type": "add"},
				}},
			}),
		}
		probe := newApprovalProbe(t, "outside-file-request", codex.MethodFileApproval, map[string]any{
			"threadId":  task.ThreadID,
			"turnId":    task.TurnID,
			"itemId":    "file-item-outside",
			"grantRoot": fixture.workspace,
		})
		fixture.client.events <- probe.event

		if got := probe.decision(t); got != "decline" {
			t.Fatalf("outside-workspace file approval decision = %q, want decline", got)
		}
		if got := fixture.service.approvalCount(); got != 0 {
			t.Fatalf("outside-workspace file approval created %d pending approval(s)", got)
		}
		if view := fixture.messenger.lastUpdate(); view.Approval != nil {
			t.Fatalf("outside-workspace file approval was shown to the user: %+v", view.Approval)
		}

		fixture.completeTask(t, domain.TaskCompleted)
	})
}

func TestServiceCancelWaitsForTurnConfirmation(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "cancel-confirmation-task")
	if err := fixture.service.HandleMessage(fixture.ctx, Message{
		EventID: "cancel-command", MessageID: "cancel-message", ChatID: task.ChatID,
		SenderOpenID: task.RequesterOpenID, ChatType: "p2p", Text: "/cancel",
	}); err != nil {
		t.Fatalf("HandleMessage(/cancel) error = %v", err)
	}

	select {
	case interrupted := <-fixture.client.interrupts:
		if interrupted.threadID != task.ThreadID || interrupted.turnID != task.TurnID {
			t.Fatalf("InterruptTurn() = %+v, want thread=%q turn=%q", interrupted, task.ThreadID, task.TurnID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("InterruptTurn() was not called")
	}
	current, ok := fixture.state.GetTask(task.ID)
	if !ok || isTerminal(current.Status) {
		t.Fatalf("task finalized before turn/completed confirmation: %+v, ok=%v", current, ok)
	}
	session, ok := fixture.state.GetSession(task.ChatID, task.RequesterOpenID)
	if !ok || session.ActiveTaskID != task.ID {
		t.Fatalf("active task cleared before turn/completed confirmation: %+v, ok=%v", session, ok)
	}

	fixture.client.events <- codex.Event{
		Kind:   codex.EventNotification,
		Method: "turn/completed",
		Params: rawJSON(t, map[string]any{
			"threadId": task.ThreadID,
			"turnId":   task.TurnID,
			"turn":     map[string]any{"id": task.TurnID, "status": "interrupted"},
		}),
	}
	waitFor(t, func() bool {
		finished, found := fixture.state.GetTask(task.ID)
		return found && finished.Status == domain.TaskCanceled
	})
	finished, _ := fixture.state.GetTask(task.ID)
	if !strings.Contains(finished.Error, "canceled by user") {
		t.Fatalf("canceled task error = %q", finished.Error)
	}
	session, ok = fixture.state.GetSession(task.ChatID, task.RequesterOpenID)
	if !ok || session.ActiveTaskID != "" {
		t.Fatalf("session remained busy after cancellation confirmation: %+v, ok=%v", session, ok)
	}
	if view := fixture.messenger.lastUpdate(); view.Task.Status != domain.TaskCanceled {
		t.Fatalf("final cancellation card = %+v", view)
	}
}

func TestServiceOnlyRequesterCanCancelGroupTask(t *testing.T) {
	fixture := newGroupEdgeFixture(t, time.Minute)
	if err := fixture.service.HandleMessage(fixture.ctx, Message{
		EventID: "group-task", MessageID: "group-task-message", ChatID: "group-chat-1",
		SenderOpenID: "ou_allowed", ChatType: "group", Text: "run group task", Mentioned: true,
	}); err != nil {
		t.Fatalf("HandleMessage(group task) error = %v", err)
	}
	var task domain.Task
	waitFor(t, func() bool {
		tasks := fixture.state.ListTasks()
		if len(tasks) != 1 || tasks[0].TurnID == "" || tasks[0].Status != domain.TaskRunning {
			return false
		}
		task = tasks[0]
		return true
	})

	if err := fixture.service.HandleMessage(fixture.ctx, Message{
		EventID: "other-user-cancel", MessageID: "other-user-cancel-message", ChatID: task.ChatID,
		SenderOpenID: "ou_other", ChatType: "group", Text: "/cancel", Mentioned: true,
	}); err != nil {
		t.Fatalf("HandleMessage(other user /cancel) error = %v", err)
	}
	select {
	case interrupted := <-fixture.client.interrupts:
		t.Fatalf("another allowed user interrupted the task: %+v", interrupted)
	default:
	}
	current, ok := fixture.state.GetTask(task.ID)
	if !ok || current.Status != domain.TaskRunning {
		t.Fatalf("task after unauthorized cancel = %+v, ok=%v", current, ok)
	}
	session, ok := fixture.state.GetSession(task.ChatID, task.RequesterOpenID)
	if !ok || session.ActiveTaskID != task.ID {
		t.Fatalf("session after unauthorized cancel = %+v, ok=%v", session, ok)
	}
	if replies := messengerReplies(fixture.messenger); len(replies) != 1 || replies[0] != "当前没有运行中的任务。" {
		t.Fatalf("other-user cancel replies = %#v", replies)
	}

	if err := fixture.service.HandleMessage(fixture.ctx, Message{
		EventID: "requester-cancel", MessageID: "requester-cancel-message", ChatID: task.ChatID,
		SenderOpenID: task.RequesterOpenID, ChatType: "group", Text: "/cancel", Mentioned: true,
	}); err != nil {
		t.Fatalf("HandleMessage(requester /cancel) error = %v", err)
	}
	select {
	case interrupted := <-fixture.client.interrupts:
		if interrupted.threadID != task.ThreadID || interrupted.turnID != task.TurnID {
			t.Fatalf("requester InterruptTurn() = %+v", interrupted)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("requester cancellation did not interrupt the turn")
	}
	fixture.client.events <- codex.Event{
		Kind:   codex.EventNotification,
		Method: "turn/completed",
		Params: rawJSON(t, map[string]any{
			"threadId": task.ThreadID,
			"turnId":   task.TurnID,
			"turn":     map[string]any{"id": task.TurnID, "status": "interrupted"},
		}),
	}
	waitFor(t, func() bool {
		finished, found := fixture.state.GetTask(task.ID)
		return found && finished.Status == domain.TaskCanceled
	})
}

func TestServicePrivateHelpIgnoresGroupChatAllowlist(t *testing.T) {
	fixture := newGroupEdgeFixture(t, time.Minute)
	if err := fixture.service.HandleMessage(fixture.ctx, Message{
		EventID: "private-help", MessageID: "private-help-message", ChatID: "private-chat-not-in-group-list",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "/help",
	}); err != nil {
		t.Fatal(err)
	}
	replies := messengerReplies(fixture.messenger)
	if len(replies) != 1 || !strings.Contains(replies[0], "/resume [序号] - 选择并切换历史会话") ||
		strings.Contains(replies[0], "恢复历史会话") || !strings.Contains(replies[0], "/help") {
		t.Fatalf("private /help replies = %#v", replies)
	}
}

func TestServiceResumeExplainsEmptyHistoryAsSelection(t *testing.T) {
	fixture := newGroupEdgeFixture(t, time.Minute)
	if err := fixture.service.HandleMessage(fixture.ctx, Message{
		EventID: "private-resume-empty", MessageID: "private-resume-empty-message", ChatID: "private-chat",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "/resume",
	}); err != nil {
		t.Fatal(err)
	}
	replies := messengerReplies(fixture.messenger)
	if len(replies) != 1 || replies[0] != "当前项目没有历史会话可供选择。" || strings.Contains(replies[0], "恢复") {
		t.Fatalf("empty /resume replies = %#v", replies)
	}
}

func TestServiceResumeCardRejectsCrossScopeAndTampering(t *testing.T) {
	fixture := newGroupEdgeFixture(t, time.Minute)
	now := time.Now().UTC()
	owner := domain.Task{
		ID: "resume-owner", ChatID: "group-chat-1", RequesterOpenID: "ou_allowed", ChatType: "group",
		Workspace: "main", Prompt: "owner", ThreadID: "thread-owner", Status: domain.TaskCompleted,
		CreatedAt: now, UpdatedAt: now,
	}
	otherUser := owner
	otherUser.ID, otherUser.RequesterOpenID, otherUser.ThreadID = "resume-other-user", "ou_other", "thread-other-user"
	otherChat := owner
	otherChat.ID, otherChat.ChatID, otherChat.ThreadID = "resume-other-chat", "other-group-chat", "thread-other-chat"
	otherWorkspace := owner
	otherWorkspace.ID, otherWorkspace.Workspace, otherWorkspace.ThreadID = "resume-other-workspace", "other", "thread-other-workspace"
	running := owner
	running.ID, running.ThreadID, running.Status = "resume-running", "thread-running", domain.TaskRunning
	mixedOwner := owner
	mixedOwner.ID, mixedOwner.ThreadID = "resume-mixed-owner", "thread-mixed"
	mixedOther := otherUser
	mixedOther.ID, mixedOther.ThreadID = "resume-mixed-other", "thread-mixed"
	for _, task := range []domain.Task{owner, otherUser, otherChat, otherWorkspace, running, mixedOwner, mixedOther} {
		if err := fixture.state.SaveTask(task); err != nil {
			t.Fatal(err)
		}
	}

	invalid := []CardAction{
		{EventID: "resume-wrong-user", ChatID: owner.ChatID, MessageID: "resume-card", OperatorOpenID: "ou_other", TaskID: owner.ID, Action: "resume"},
		{EventID: "resume-other-owner", ChatID: owner.ChatID, MessageID: "resume-card", OperatorOpenID: owner.RequesterOpenID, TaskID: otherUser.ID, Action: "resume"},
		{EventID: "resume-other-chat", ChatID: owner.ChatID, MessageID: "resume-card", OperatorOpenID: owner.RequesterOpenID, TaskID: otherChat.ID, Action: "resume"},
		{EventID: "resume-other-workspace", ChatID: owner.ChatID, MessageID: "resume-card", OperatorOpenID: owner.RequesterOpenID, TaskID: otherWorkspace.ID, Action: "resume"},
		{EventID: "resume-running", ChatID: owner.ChatID, MessageID: "resume-card", OperatorOpenID: owner.RequesterOpenID, TaskID: running.ID, Action: "resume"},
		{EventID: "resume-mixed-owner", ChatID: owner.ChatID, MessageID: "resume-card", OperatorOpenID: owner.RequesterOpenID, TaskID: mixedOwner.ID, Action: "resume"},
		{EventID: "resume-tampered", ChatID: owner.ChatID, MessageID: "resume-card", OperatorOpenID: owner.RequesterOpenID, TaskID: "missing-task", Action: "resume"},
	}
	for _, action := range invalid {
		result, err := fixture.service.HandleCardAction(fixture.ctx, action)
		if err != nil || result.Message != "历史会话不存在、已失效或无权切换" {
			t.Fatalf("invalid resume %q = (%+v, %v)", action.EventID, result, err)
		}
	}
	if session, ok := fixture.state.GetSession(owner.ChatID, owner.RequesterOpenID); ok && session.ThreadID != "" {
		t.Fatalf("invalid resume changed owner session: %+v", session)
	}

	result, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "resume-valid", ChatID: owner.ChatID, MessageID: "resume-card",
		OperatorOpenID: owner.RequesterOpenID, TaskID: owner.ID, Action: "resume",
	})
	if err != nil || result.Message != "已切换到所选历史会话，继续发送消息即可。" {
		t.Fatalf("valid resume = (%+v, %v)", result, err)
	}
	session, ok := fixture.state.GetSession(owner.ChatID, owner.RequesterOpenID)
	if !ok || session.ThreadID != owner.ThreadID {
		t.Fatalf("valid resume session = %+v, ok=%v", session, ok)
	}
}

func TestServiceGroupMembersUseIndependentSessions(t *testing.T) {
	fixture := newGroupEdgeFixture(t, time.Minute)
	if err := fixture.service.HandleMessage(fixture.ctx, Message{
		EventID: "group-owner-task", MessageID: "group-owner-message", ChatID: "group-chat-1",
		SenderOpenID: "ou_allowed", ChatType: "group", Text: "run group task", Mentioned: true,
	}); err != nil {
		t.Fatalf("HandleMessage(group owner task) error = %v", err)
	}
	var task domain.Task
	waitFor(t, func() bool {
		tasks := fixture.state.ListTasks()
		if len(tasks) != 1 || tasks[0].Status != domain.TaskRunning || tasks[0].TurnID == "" {
			return false
		}
		task = tasks[0]
		return true
	})

	if err := fixture.service.HandleMessage(fixture.ctx, Message{
		EventID: "group-other-task", MessageID: "group-other-message", ChatID: task.ChatID,
		SenderOpenID: "ou_other", ChatType: "group", Text: "replace group task", Mentioned: true,
	}); err != nil {
		t.Fatalf("HandleMessage(other group member) error = %v", err)
	}
	select {
	case interrupted := <-fixture.client.interrupts:
		t.Fatalf("another group member interrupted the task: %+v", interrupted)
	default:
	}
	var other domain.Task
	waitFor(t, func() bool {
		tasks := fixture.state.ListTasks()
		if len(tasks) != 2 {
			return false
		}
		for _, current := range tasks {
			if current.RequesterOpenID == "ou_other" && current.Status == domain.TaskRunning && current.TurnID != "" {
				other = current
			}
		}
		return other.ID != "" && fixture.client.turnStartCount() == 2
	})
	ownerSession, ownerOK := fixture.state.GetSession(task.ChatID, task.RequesterOpenID)
	otherSession, otherOK := fixture.state.GetSession(other.ChatID, other.RequesterOpenID)
	if !ownerOK || !otherOK || ownerSession.ActiveTaskID != task.ID || otherSession.ActiveTaskID != other.ID || ownerSession.ThreadID == otherSession.ThreadID {
		t.Fatalf("group sessions are not isolated: owner=%+v (%v), other=%+v (%v)", ownerSession, ownerOK, otherSession, otherOK)
	}
	if replies := messengerReplies(fixture.messenger); len(replies) != 0 {
		t.Fatalf("independent group task produced replies = %#v", replies)
	}

	fixture.client.events <- codex.Event{
		Kind:   codex.EventNotification,
		Method: "turn/completed",
		Params: rawJSON(t, map[string]any{
			"threadId": task.ThreadID,
			"turnId":   task.TurnID,
			"turn":     map[string]any{"id": task.TurnID, "status": "completed"},
		}),
	}
	waitFor(t, func() bool {
		finished, ok := fixture.state.GetTask(task.ID)
		return ok && finished.Status == domain.TaskCompleted
	})
	fixture.client.events <- codex.Event{
		Kind:   codex.EventNotification,
		Method: "turn/completed",
		Params: rawJSON(t, map[string]any{
			"threadId": other.ThreadID,
			"turnId":   other.TurnID,
			"turn":     map[string]any{"id": other.TurnID, "status": "completed"},
		}),
	}
	waitFor(t, func() bool {
		finished, ok := fixture.state.GetTask(other.ID)
		return ok && finished.Status == domain.TaskCompleted
	})
}

func TestServiceProcessExitFailsActiveTaskAndReturnsError(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "process-exit-task")
	fixture.client.events <- codex.Event{Kind: codex.EventProcessExit, Err: errors.New("codex crashed")}

	runErr := fixture.waitRunResult(t)
	if runErr == nil || !strings.Contains(runErr.Error(), "codex app-server exited: codex crashed") {
		t.Fatalf("Service.Run() error = %v", runErr)
	}
	waitFor(t, func() bool {
		failed, ok := fixture.state.GetTask(task.ID)
		return ok && failed.Status == domain.TaskFailed
	})
	failed, _ := fixture.state.GetTask(task.ID)
	if !strings.Contains(failed.Error, "codex app-server exited: codex crashed") {
		t.Fatalf("failed task error = %q", failed.Error)
	}
	session, ok := fixture.state.GetSession(task.ChatID, task.RequesterOpenID)
	if !ok || session.ActiveTaskID != "" {
		t.Fatalf("session remained busy after process exit: %+v, ok=%v", session, ok)
	}
	if view := fixture.messenger.lastUpdate(); view.Task.Status != domain.TaskFailed {
		t.Fatalf("process-exit task card = %+v", view)
	}
}

type edgeFixture struct {
	ctx               context.Context
	cancel            context.CancelFunc
	cfg               config.Config
	workspace         string
	state             *store.Store
	client            *edgeCodex
	messenger         *fakeMessenger
	service           *Service
	runDone           chan error
	runResultConsumed bool
}

func newEdgeFixture(t *testing.T, approvalTimeout time.Duration) *edgeFixture {
	t.Helper()
	cfg := testConfig(t)
	if approvalTimeout > 0 {
		cfg.ApprovalTimeout = approvalTimeout
	}
	return newEdgeFixtureWithConfig(t, cfg)
}

func newGroupEdgeFixture(t *testing.T, approvalTimeout time.Duration) *edgeFixture {
	t.Helper()
	workspace := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.json")
	data, err := json.Marshal(map[string]any{
		"default_workspace":    "main",
		"workspaces":           map[string]string{"main": workspace},
		"allowed_open_ids":     []string{"ou_allowed", "ou_other"},
		"allowed_chat_ids":     []string{"group-chat-1"},
		"allow_group_chats":    true,
		"task_timeout":         "2m",
		"approval_timeout":     "1m",
		"max_concurrent_tasks": 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if approvalTimeout > 0 {
		cfg.ApprovalTimeout = approvalTimeout
	}
	return newEdgeFixtureWithConfig(t, cfg)
}

func newEdgeFixtureWithConfig(t *testing.T, cfg config.Config) *edgeFixture {
	t.Helper()
	workspace, ok := cfg.Workspace(cfg.DefaultWorkspace)
	if !ok {
		t.Fatal("default workspace is not configured")
	}
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	client := newEdgeCodex()
	messenger := &fakeMessenger{}
	service, err := NewService(ctx, cfg, state, client, messenger, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		cancel()
		_ = state.Close()
		t.Fatal(err)
	}
	runDone := make(chan error, 1)
	go func() { runDone <- service.Run(ctx) }()
	fixture := &edgeFixture{
		ctx: ctx, cancel: cancel, cfg: cfg, workspace: workspace, state: state,
		client: client, messenger: messenger, service: service, runDone: runDone,
	}
	t.Cleanup(func() {
		cancel()
		if !fixture.runResultConsumed {
			select {
			case err := <-runDone:
				if err != nil {
					t.Errorf("Service.Run() error = %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Error("Service.Run() did not stop")
			}
		}
		if err := state.Close(); err != nil {
			t.Errorf("store.Close() error = %v", err)
		}
	})
	return fixture
}

func (f *edgeFixture) waitRunResult(t *testing.T) error {
	t.Helper()
	select {
	case err := <-f.runDone:
		f.runResultConsumed = true
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("Service.Run() did not return")
		return nil
	}
}

func (f *edgeFixture) startTask(t *testing.T, eventID string) domain.Task {
	t.Helper()
	if err := f.service.HandleMessage(f.ctx, Message{
		EventID: eventID, MessageID: eventID + "-message", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "run edge behavior",
	}); err != nil {
		t.Fatalf("HandleMessage() error = %v", err)
	}
	var task domain.Task
	waitFor(t, func() bool {
		tasks := f.state.ListTasks()
		if len(tasks) != 1 || tasks[0].TurnID == "" || tasks[0].Status != domain.TaskRunning {
			return false
		}
		task = tasks[0]
		return true
	})
	return task
}

func (f *edgeFixture) sendSafeFileApproval(t *testing.T, task domain.Task, requestID string) *approvalProbe {
	t.Helper()
	itemID := requestID + "-item"
	f.client.events <- codex.Event{
		Kind:   codex.EventNotification,
		Method: "item/fileChange/patchUpdated",
		Params: rawJSON(t, map[string]any{
			"threadId": task.ThreadID,
			"turnId":   task.TurnID,
			"itemId":   itemID,
			"changes": []map[string]any{{
				"path": filepath.Join(f.workspace, requestID+".go"),
				"diff": "+package bridge",
				"kind": map[string]any{"type": "add"},
			}},
		}),
	}
	probe := newApprovalProbe(t, requestID, codex.MethodFileApproval, map[string]any{
		"threadId":  task.ThreadID,
		"turnId":    task.TurnID,
		"itemId":    itemID,
		"grantRoot": f.workspace,
	})
	f.client.events <- probe.event
	return probe
}

func (f *edgeFixture) completeTask(t *testing.T, want domain.TaskStatus) {
	t.Helper()
	tasks := f.state.ListTasks()
	if len(tasks) != 1 {
		t.Fatalf("tasks = %d, want 1", len(tasks))
	}
	task := tasks[0]
	status := "completed"
	if want == domain.TaskInterrupted || want == domain.TaskCanceled {
		status = "interrupted"
	} else if want == domain.TaskFailed {
		status = "failed"
	}
	f.client.events <- codex.Event{
		Kind:   codex.EventNotification,
		Method: "turn/completed",
		Params: rawJSON(t, map[string]any{
			"threadId": task.ThreadID,
			"turnId":   task.TurnID,
			"turn":     map[string]any{"id": task.TurnID, "status": status},
		}),
	}
	waitFor(t, func() bool {
		current, ok := f.state.GetTask(task.ID)
		return ok && current.Status == want
	})
}

type interruptedTurn struct {
	threadID string
	turnID   string
}

type edgeCodex struct {
	events       chan codex.Event
	interrupts   chan interruptedTurn
	mu           sync.Mutex
	threadStarts int
	turnStarts   int
}

func newEdgeCodex() *edgeCodex {
	return &edgeCodex{
		events:     make(chan codex.Event, 32),
		interrupts: make(chan interruptedTurn, 4),
	}
}

func (f *edgeCodex) Events() <-chan codex.Event { return f.events }

func (f *edgeCodex) ThreadStart(context.Context, codex.ThreadStartParams) (codex.Thread, error) {
	f.mu.Lock()
	f.threadStarts++
	id := fmt.Sprintf("thread-edge-%d", f.threadStarts)
	f.mu.Unlock()
	return codex.Thread{ID: id}, nil
}

func (f *edgeCodex) ThreadResume(_ context.Context, params codex.ThreadResumeParams) (codex.Thread, error) {
	return codex.Thread{ID: params.ThreadID}, nil
}

func (f *edgeCodex) TurnStart(context.Context, codex.TurnStartParams) (codex.Turn, error) {
	f.mu.Lock()
	f.turnStarts++
	id := fmt.Sprintf("turn-edge-%d", f.turnStarts)
	f.mu.Unlock()
	return codex.Turn{ID: id}, nil
}

func (f *edgeCodex) InterruptTurn(ctx context.Context, threadID, turnID string) error {
	select {
	case f.interrupts <- interruptedTurn{threadID: threadID, turnID: turnID}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *edgeCodex) turnStartCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.turnStarts
}

func messengerReplies(messenger *fakeMessenger) []string {
	messenger.mu.Lock()
	defer messenger.mu.Unlock()
	return append([]string(nil), messenger.replies...)
}

func waitForApproval(t *testing.T, messenger *fakeMessenger, taskID string) domain.Approval {
	t.Helper()
	var approval domain.Approval
	waitFor(t, func() bool {
		view := messenger.lastUpdate()
		if view.Task.ID != taskID || view.Approval == nil {
			return false
		}
		approval = *view.Approval
		return true
	})
	return approval
}

func (s *Service) approvalCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.approvals)
}

type approvalProbe struct {
	event     codex.Event
	client    *codex.Client
	transport *approvalTransport
}

func newApprovalProbe(t *testing.T, id, method string, params any) *approvalProbe {
	t.Helper()
	transport := newApprovalTransport()
	client := codex.NewClient(transport, codex.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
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
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := client.Close(ctx); err != nil {
			t.Errorf("codex client Close() error = %v", err)
		}
	})
	return &approvalProbe{event: event, client: client, transport: transport}
}

func (p *approvalProbe) decision(t *testing.T) string {
	t.Helper()
	select {
	case response := <-p.transport.responses:
		var envelope struct {
			Result struct {
				Decision string `json:"decision"`
			} `json:"result"`
		}
		if err := json.Unmarshal(response, &envelope); err != nil {
			t.Fatalf("decode approval response: %v; response=%s", err, response)
		}
		return envelope.Result.Decision
	case <-time.After(filePatchWaitTimeout + time.Second):
		t.Fatal("approval response was not written")
		return ""
	}
}

type approvalTransport struct {
	reader       *io.PipeReader
	serverWriter *io.PipeWriter
	responses    chan []byte
	done         chan struct{}
	closeOnce    sync.Once
}

func newApprovalTransport() *approvalTransport {
	reader, writer := io.Pipe()
	return &approvalTransport{
		reader: reader, serverWriter: writer, responses: make(chan []byte, 4), done: make(chan struct{}),
	}
}

func (t *approvalTransport) Read(buffer []byte) (int, error) {
	return t.reader.Read(buffer)
}

func (t *approvalTransport) Write(buffer []byte) (int, error) {
	copyOfBuffer := append([]byte(nil), buffer...)
	select {
	case t.responses <- copyOfBuffer:
		return len(buffer), nil
	case <-t.done:
		return 0, io.ErrClosedPipe
	}
}

func (t *approvalTransport) Close() error {
	var closeErr error
	t.closeOnce.Do(func() {
		closeErr = t.reader.Close()
		_ = t.serverWriter.Close()
		close(t.done)
	})
	return closeErr
}

func (t *approvalTransport) Wait() error {
	<-t.done
	return nil
}

func (t *approvalTransport) Kill() error { return t.Close() }

func (t *approvalTransport) send(value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if _, err := t.serverWriter.Write(payload); err != nil {
		return fmt.Errorf("send app-server request: %w", err)
	}
	return nil
}
