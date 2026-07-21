package bridge

import (
	"testing"

	"github.com/lianyorker/codex-feishu-bridge/internal/codex"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

func TestFinalizerDoesNotDeleteRoutingReassignedToNewTask(t *testing.T) {
	cfg := testConfig(t)
	cfg.MaxConcurrentTasks = 2
	fixture := newEdgeFixtureWithConfig(t, cfg)
	first := fixture.startTask(t, "routing-owner-first")
	firstRuntime := fixture.service.runtimeForTask(first.ID)
	if firstRuntime == nil {
		t.Fatal("first task runtime is missing")
	}

	terminalStarted := make(chan struct{})
	releaseTerminal := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(releaseTerminal)
		}
	}()
	fixture.service.messenger = &blockingTerminalCardMessenger{
		fakeMessenger: fixture.messenger,
		started:       terminalStarted,
		release:       releaseTerminal,
	}
	fixture.client.events <- codex.Event{
		Kind:   codex.EventNotification,
		Method: "turn/completed",
		Params: rawJSON(t, map[string]any{
			"threadId": first.ThreadID,
			"turnId":   first.TurnID,
			"turn":     map[string]any{"id": first.TurnID, "status": "completed"},
		}),
	}
	waitForRaceSignal(t, terminalStarted, "first terminal card update did not start")
	if current, ok := fixture.state.GetTask(first.ID); !ok || current.Status != domain.TaskCompleted {
		t.Fatalf("first task before replacement = %+v, ok=%v", current, ok)
	}

	if err := fixture.service.HandleMessage(fixture.ctx, Message{
		EventID: "routing-owner-second", MessageID: "routing-owner-second-message", ChatID: first.ChatID,
		SenderOpenID: first.RequesterOpenID, ChatType: "p2p", Text: "run second task on the same thread",
	}); err != nil {
		t.Fatal(err)
	}
	var second domain.Task
	waitFor(t, func() bool {
		for _, task := range fixture.state.ListTasks() {
			if task.ID != first.ID && task.Status == domain.TaskRunning && task.ThreadID == first.ThreadID && task.TurnID != "" {
				second = task
				return true
			}
		}
		return false
	})
	fixture.service.mu.Lock()
	threadOwner := fixture.service.byThread[first.ThreadID]
	turnOwner := fixture.service.byTurn[second.TurnID]
	fixture.service.mu.Unlock()
	if threadOwner != second.ID || turnOwner != second.ID {
		t.Fatalf("routing before old cleanup = thread:%q turn:%q, want %q", threadOwner, turnOwner, second.ID)
	}

	close(releaseTerminal)
	released = true
	waitForRaceSignal(t, firstRuntime.finished, "first finalizer did not finish")
	fixture.service.mu.Lock()
	threadOwner = fixture.service.byThread[first.ThreadID]
	turnOwner = fixture.service.byTurn[second.TurnID]
	fixture.service.mu.Unlock()
	if threadOwner != second.ID || turnOwner != second.ID {
		t.Fatalf("old finalizer deleted reassigned routing: thread:%q turn:%q, want %q", threadOwner, turnOwner, second.ID)
	}

	fixture.client.events <- codex.Event{
		Kind:   codex.EventNotification,
		Method: "turn/completed",
		Params: rawJSON(t, map[string]any{
			"threadId": second.ThreadID,
			"turn":     map[string]any{"id": second.TurnID, "status": "completed"},
		}),
	}
	waitFor(t, func() bool {
		current, ok := fixture.state.GetTask(second.ID)
		return ok && current.Status == domain.TaskCompleted
	})
}
