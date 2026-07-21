package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWithDefaultsEnablesDefaultModeRequestUserInputOnlyForAppServer(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "default app server",
			want: []string{"app-server", "--stdio", "--enable", "default_mode_request_user_input"},
		},
		{
			name: "explicit app server",
			args: []string{"app-server", "--stdio"},
			want: []string{"app-server", "--stdio", "--enable", "default_mode_request_user_input"},
		},
		{
			name: "already enabled",
			args: []string{"app-server", "--stdio", "--enable", "default_mode_request_user_input"},
			want: []string{"app-server", "--stdio", "--enable", "default_mode_request_user_input"},
		},
		{
			name: "already enabled equals form",
			args: []string{"app-server", "--stdio", "--enable=default_mode_request_user_input"},
			want: []string{"app-server", "--stdio", "--enable=default_mode_request_user_input"},
		},
		{
			name: "non app server",
			args: []string{"features", "list"},
			want: []string{"features", "list"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := withDefaults(Options{Args: test.args}).Args
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("withDefaults().Args = %#v, want %#v", got, test.want)
			}
			if second := withDefaults(Options{Args: got}).Args; !reflect.DeepEqual(second, test.want) {
				t.Fatalf("second withDefaults().Args = %#v, want %#v", second, test.want)
			}
		})
	}
}

func TestInitializeAndTypedMethods(t *testing.T) {
	transport := newMemoryTransport("")
	serverErr := make(chan error, 1)
	finishServer := make(chan struct{})
	go func() {
		serverErr <- func() error {
			request, err := transport.readClientMessage()
			if err != nil {
				return err
			}
			if got := stringField(request, "method"); got != "initialize" {
				return errors.New("first request was not initialize: " + got)
			}
			if err := transport.respond(request, map[string]any{
				"userAgent": "codex-test",
				"codexHome": "C:/test/.codex",
			}); err != nil {
				return err
			}
			initialized, err := transport.readClientMessage()
			if err != nil || stringField(initialized, "method") != "initialized" {
				return errors.New("initialized notification missing")
			}

			for _, expected := range []struct {
				method string
				result any
			}{
				{"thread/start", map[string]any{"thread": map[string]any{"id": "thread-1"}}},
				{"thread/resume", map[string]any{"thread": map[string]any{"id": "thread-1"}}},
				{"turn/start", map[string]any{"turn": map[string]any{"id": "turn-1"}}},
				{"turn/interrupt", map[string]any{}},
			} {
				request, readErr := transport.readClientMessage()
				if readErr != nil {
					return readErr
				}
				if got := stringField(request, "method"); got != expected.method {
					return errors.New("unexpected method: " + got)
				}
				if respondErr := transport.respond(request, expected.result); respondErr != nil {
					return respondErr
				}
			}
			<-finishServer
			return nil
		}()
	}()

	client := NewClient(transport, Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	initialized, err := client.Initialize(ctx, InitializeParams{ClientInfo: ClientInfo{
		Name: "test_bridge", Version: "1.0.0",
	}})
	if err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	if initialized.UserAgent != "codex-test" {
		t.Fatalf("Initialize().UserAgent = %q", initialized.UserAgent)
	}
	thread, err := client.StartThread(ctx, ThreadStartParams{CWD: "D:/repo"})
	if err != nil || thread.ID != "thread-1" {
		t.Fatalf("StartThread() = %#v, %v", thread, err)
	}
	resumed, err := client.ResumeThread(ctx, thread.ID)
	if err != nil || resumed.ID != thread.ID {
		t.Fatalf("ResumeThread() = %#v, %v", resumed, err)
	}
	turn, err := client.StartTurn(ctx, thread.ID, "run tests")
	if err != nil || turn.ID != "turn-1" {
		t.Fatalf("StartTurn() = %#v, %v", turn, err)
	}
	if err := client.InterruptTurn(ctx, thread.ID, turn.ID); err != nil {
		t.Fatalf("InterruptTurn() error = %v", err)
	}
	close(finishServer)
	transport.finish(nil)
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func TestThreadDiscoveryReadAndFork(t *testing.T) {
	transport := newMemoryTransport("")
	requests := make(chan map[string]json.RawMessage, 4)
	serverErr := make(chan error, 1)
	go func() {
		responses := []any{
			map[string]any{
				"data": []any{map[string]any{
					"id": "thread-external", "cwd": "D:/repo", "preview": "fix tests",
					"source": "cli", "status": map[string]any{"type": "notLoaded"},
					"createdAt": int64(10), "updatedAt": int64(20), "turns": []any{},
				}},
				"nextCursor": "next-page",
			},
			map[string]any{"thread": map[string]any{
				"id": "thread-external", "cwd": "D:/repo", "source": "cli",
				"status": map[string]any{"type": "notLoaded"},
				"turns": []any{map[string]any{
					"id": "turn-1", "status": "completed", "items": []any{},
				}},
			}},
			map[string]any{"thread": map[string]any{
				"id": "thread-managed", "forkedFromId": "thread-external", "cwd": "D:/repo",
				"source": "appServer", "status": map[string]any{"type": "idle"}, "turns": []any{},
			}},
			map[string]any{"status": "unsubscribed"},
		}
		for _, response := range responses {
			request, err := transport.readClientMessage()
			if err != nil {
				serverErr <- err
				return
			}
			requests <- request
			if err := transport.respond(request, response); err != nil {
				serverErr <- err
				return
			}
		}
		serverErr <- nil
	}()

	client := NewClient(transport, Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	listed, err := client.ThreadList(ctx, ThreadListParams{
		CWD: []string{"D:/repo"}, Limit: 10, SortKey: "updated_at", SortDirection: "desc",
		SourceKinds: []string{"cli", "vscode", "appServer"}, UseStateDBOnly: true,
	})
	if err != nil || len(listed.Data) != 1 || listed.Data[0].ID != "thread-external" || listed.Data[0].Status.Type != "notLoaded" {
		t.Fatalf("ThreadList() = %#v, %v", listed, err)
	}
	thread, err := client.ThreadRead(ctx, ThreadReadParams{ThreadID: "thread-external", IncludeTurns: true})
	if err != nil || len(thread.Turns) != 1 || thread.Turns[0].Status != "completed" {
		t.Fatalf("ThreadRead() = %#v, %v", thread, err)
	}
	forked, err := client.ThreadFork(ctx, ThreadForkParams{
		ThreadID: thread.ID, CWD: "D:/repo", RuntimeWorkspaceRoots: []string{"D:/repo"},
	})
	if err != nil || forked.ID != "thread-managed" || forked.ForkedFromID != thread.ID {
		t.Fatalf("ThreadFork() = %#v, %v", forked, err)
	}
	unsubscribed, err := client.ThreadUnsubscribe(ctx, ThreadUnsubscribeParams{ThreadID: forked.ID})
	if err != nil || unsubscribed.Status != "unsubscribed" {
		t.Fatalf("ThreadUnsubscribe() = %#v, %v", unsubscribed, err)
	}

	for _, method := range []string{"thread/list", "thread/read", "thread/fork", "thread/unsubscribe"} {
		request := <-requests
		if got := stringField(request, "method"); got != method {
			t.Fatalf("method = %q, want %q", got, method)
		}
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
	transport.finish(nil)
}

func TestV01444SafetyFieldsSerializeAcrossThreadAndTurnRequests(t *testing.T) {
	transport := newMemoryTransport("")
	requests := make(chan map[string]json.RawMessage, 3)
	serverErr := make(chan error, 1)
	go func() {
		for _, result := range []any{
			map[string]any{"thread": map[string]any{"id": "thread-1"}},
			map[string]any{"thread": map[string]any{"id": "thread-1"}},
			map[string]any{"turn": map[string]any{"id": "turn-1"}},
		} {
			request, err := transport.readClientMessage()
			if err != nil {
				serverErr <- err
				return
			}
			requests <- request
			if err := transport.respond(request, result); err != nil {
				serverErr <- err
				return
			}
		}
		serverErr <- nil
	}()

	client := NewClient(transport, Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	workspace := "D:/repo"
	startParams := ThreadStartParams{
		CWD:                   workspace,
		ApprovalsReviewer:     ApprovalsReviewerUser,
		RuntimeWorkspaceRoots: []string{workspace},
	}
	if _, err := client.ThreadStart(ctx, startParams); err != nil {
		t.Fatalf("ThreadStart() error = %v", err)
	}
	if _, err := client.ThreadResume(ctx, ThreadResumeParams{
		ThreadID:              "thread-1",
		CWD:                   workspace,
		ApprovalsReviewer:     ApprovalsReviewerUser,
		RuntimeWorkspaceRoots: []string{workspace},
	}); err != nil {
		t.Fatalf("ThreadResume() error = %v", err)
	}
	if _, err := client.TurnStart(ctx, TurnStartParams{
		ThreadID:              "thread-1",
		Input:                 []Input{TextInput("run tests")},
		ApprovalsReviewer:     ApprovalsReviewerUser,
		RuntimeWorkspaceRoots: []string{workspace},
	}); err != nil {
		t.Fatalf("TurnStart() error = %v", err)
	}

	for _, method := range []string{"thread/start", "thread/resume", "turn/start"} {
		request := <-requests
		if got := stringField(request, "method"); got != method {
			t.Fatalf("method = %q, want %q", got, method)
		}
		var params struct {
			ApprovalsReviewer     ApprovalsReviewer `json:"approvalsReviewer"`
			RuntimeWorkspaceRoots []string          `json:"runtimeWorkspaceRoots"`
		}
		if err := json.Unmarshal(request["params"], &params); err != nil {
			t.Fatalf("decode %s params: %v", method, err)
		}
		if params.ApprovalsReviewer != ApprovalsReviewerUser {
			t.Fatalf("%s approvalsReviewer = %q, want %q", method, params.ApprovalsReviewer, ApprovalsReviewerUser)
		}
		if len(params.RuntimeWorkspaceRoots) != 1 || params.RuntimeWorkspaceRoots[0] != workspace {
			t.Fatalf("%s runtimeWorkspaceRoots = %#v, want [%q]", method, params.RuntimeWorkspaceRoots, workspace)
		}
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
	transport.finish(nil)
}

func TestTurnStartSerializesImageInputAndSandboxPolicy(t *testing.T) {
	tests := []struct {
		name       string
		policy     any
		wantParams string
	}{
		{
			name:       "read only",
			policy:     ReadOnlySandboxPolicy(),
			wantParams: `{"threadId":"thread-1","input":[{"type":"text","text":"analyze image"},{"type":"localImage","path":"C:/bridge/image.png"}],"sandboxPolicy":{"type":"readOnly"}}`,
		},
		{
			name:       "workspace write",
			policy:     WorkspaceWriteSandboxPolicy(),
			wantParams: `{"threadId":"thread-1","input":[{"type":"text","text":"analyze image"},{"type":"localImage","path":"C:/bridge/image.png"}],"sandboxPolicy":{"type":"workspaceWrite"}}`,
		},
		{
			name:       "danger full access",
			policy:     DangerFullAccessSandboxPolicy(),
			wantParams: `{"threadId":"thread-1","input":[{"type":"text","text":"analyze image"},{"type":"localImage","path":"C:/bridge/image.png"}],"sandboxPolicy":{"type":"dangerFullAccess"}}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			transport := newMemoryTransport("")
			requestCh := make(chan map[string]json.RawMessage, 1)
			serverErr := make(chan error, 1)
			go func() {
				request, err := transport.readClientMessage()
				if err != nil {
					serverErr <- err
					return
				}
				requestCh <- request
				serverErr <- transport.respond(request, map[string]any{"turn": map[string]any{"id": "turn-1"}})
			}()

			client := NewClient(transport, Options{})
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			turn, err := client.TurnStart(ctx, TurnStartParams{
				ThreadID: "thread-1",
				Input: []Input{
					TextInput("analyze image"),
					LocalImageInput("C:/bridge/image.png"),
				},
				SandboxPolicy: test.policy,
			})
			if err != nil || turn.ID != "turn-1" {
				t.Fatalf("TurnStart() = %#v, %v", turn, err)
			}
			request := <-requestCh
			if got := stringField(request, "method"); got != "turn/start" {
				t.Fatalf("method = %q, want turn/start", got)
			}
			if got := string(request["params"]); got != test.wantParams {
				t.Fatalf("turn/start params = %s, want %s", got, test.wantParams)
			}
			if err := <-serverErr; err != nil {
				t.Fatal(err)
			}
			transport.finish(nil)
		})
	}
}

func TestConcurrentCallsPairResponsesByID(t *testing.T) {
	transport := newMemoryTransport("")
	go func() {
		first, _ := transport.readClientMessage()
		second, _ := transport.readClientMessage()
		_ = transport.respond(second, map[string]any{"value": stringField(second, "method")})
		_ = transport.respond(first, map[string]any{"value": stringField(first, "method")})
	}()

	client := NewClient(transport, Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	type result struct {
		Value string `json:"value"`
	}
	results := make(chan result, 2)
	errorsCh := make(chan error, 2)
	for _, method := range []string{"test/one", "test/two"} {
		method := method
		go func() {
			var got result
			err := client.Call(ctx, method, struct{}{}, &got)
			results <- got
			errorsCh <- err
		}()
	}
	seen := map[string]bool{}
	for range 2 {
		if err := <-errorsCh; err != nil {
			t.Fatalf("Call() error = %v", err)
		}
		seen[(<-results).Value] = true
	}
	if !seen["test/one"] || !seen["test/two"] {
		t.Fatalf("paired results = %#v", seen)
	}
	transport.finish(nil)
}

func TestEventsAndApprovalResponse(t *testing.T) {
	transport := newMemoryTransport("")
	client := NewClient(transport, Options{})
	if err := transport.send(map[string]any{
		"method": "item/agentMessage/delta",
		"params": map[string]any{"delta": "working"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := transport.send(map[string]any{
		"id":     "approval-1",
		"method": "item/commandExecution/requestApproval",
		"params": map[string]any{"command": "go test ./..."},
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var approval *ServerRequest
	for approval == nil {
		select {
		case event := <-client.Events():
			if event.Kind == EventServerRequest {
				approval = event.Request
			}
		case <-ctx.Done():
			t.Fatal("approval event not received")
		}
	}
	if got := approval.ApprovalKind(); got != ApprovalCommand {
		t.Fatalf("ApprovalKind() = %q", got)
	}
	responseCh := make(chan map[string]json.RawMessage, 1)
	responseErrCh := make(chan error, 1)
	go func() {
		response, readErr := transport.readClientMessage()
		responseCh <- response
		responseErrCh <- readErr
	}()
	if err := approval.RespondApproval(ctx, DecisionAccept); err != nil {
		t.Fatalf("RespondApproval() error = %v", err)
	}
	if err := approval.RespondApproval(ctx, DecisionDecline); !errors.Is(err, ErrAlreadyResponded) {
		t.Fatalf("second RespondApproval() error = %v", err)
	}
	response := <-responseCh
	if err := <-responseErrCh; err != nil {
		t.Fatal(err)
	}
	if string(response["id"]) != `"approval-1"` {
		t.Fatalf("response id = %s", response["id"])
	}
	if !bytes.Contains(response["result"], []byte(`"accept"`)) {
		t.Fatalf("response result = %s", response["result"])
	}
	transport.finish(nil)
}

func TestApprovalDecisionPayloads(t *testing.T) {
	tests := []struct {
		method   string
		decision ApprovalDecision
		want     string
	}{
		{MethodCommandApproval, DecisionAccept, "accept"},
		{MethodCommandApproval, DecisionDecline, "decline"},
		{MethodFileApproval, DecisionCancel, "cancel"},
		{MethodLegacyCommandApproval, DecisionAccept, "approved"},
		{MethodLegacyCommandApproval, DecisionDecline, "denied"},
		{MethodLegacyFileApproval, DecisionCancel, "abort"},
	}
	for _, test := range tests {
		got, err := approvalResponseDecision(test.method, test.decision)
		if err != nil {
			t.Fatalf("approvalResponseDecision(%q, %q) error = %v", test.method, test.decision, err)
		}
		if got != test.want {
			t.Fatalf("approvalResponseDecision(%q, %q) = %q, want %q", test.method, test.decision, got, test.want)
		}
	}
	if _, err := approvalResponseDecision(MethodCommandApproval, DecisionAcceptForSession); err == nil {
		t.Fatal("session-scoped approval decision was accepted")
	}
}

func TestRespondApprovalIntersectsAvailableOneShotDecisions(t *testing.T) {
	tests := []struct {
		name      string
		requested ApprovalDecision
		available []any
		want      ApprovalDecision
	}{
		{
			name:      "single accept remains accept",
			requested: DecisionAccept,
			available: []any{"accept", "acceptForSession", map[string]any{"applyNetworkPolicyAmendment": map[string]any{}}},
			want:      DecisionAccept,
		},
		{
			name:      "session-only approval falls back to decline",
			requested: DecisionAccept,
			available: []any{"acceptForSession", "decline"},
			want:      DecisionDecline,
		},
		{
			name:      "unavailable decline falls back to cancel",
			requested: DecisionDecline,
			available: []any{"cancel"},
			want:      DecisionCancel,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, transport, client := receiveServerRequestWithParams(t, MethodCommandApproval, map[string]any{
				"availableDecisions": test.available,
			})
			defer closeTestClient(t, client, transport)
			responseCh := readClientMessage(t, transport)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := request.RespondApproval(ctx, test.requested); err != nil {
				t.Fatalf("RespondApproval() error = %v", err)
			}
			response := <-responseCh
			var result struct {
				Decision ApprovalDecision `json:"decision"`
			}
			if err := json.Unmarshal(response["result"], &result); err != nil {
				t.Fatalf("decode approval response: %v", err)
			}
			if result.Decision != test.want {
				t.Fatalf("approval decision = %q, want %q", result.Decision, test.want)
			}
		})
	}
}

func TestRespondApprovalRejectsSessionScopedDecision(t *testing.T) {
	request, transport, client := receiveServerRequestWithParams(t, MethodCommandApproval, map[string]any{
		"availableDecisions": []any{"accept", "acceptForSession", "decline"},
	})
	defer closeTestClient(t, client, transport)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := request.RespondApproval(ctx, DecisionAcceptForSession); err == nil || !strings.Contains(err.Error(), "session-scoped") {
		t.Fatalf("RespondApproval(acceptForSession) error = %v", err)
	}
}

func TestRespondApprovalFailsClosedWhenNoOneShotDecisionExists(t *testing.T) {
	request, transport, client := receiveServerRequestWithParams(t, MethodCommandApproval, map[string]any{
		"availableDecisions": []any{
			"acceptForSession",
			map[string]any{"applyNetworkPolicyAmendment": map[string]any{"host": "example.com"}},
		},
	})
	defer closeTestClient(t, client, transport)
	responseCh := readClientMessage(t, transport)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := request.RespondApproval(ctx, DecisionDecline); err != nil {
		t.Fatalf("RespondApproval() error = %v", err)
	}
	response := <-responseCh
	var rpcErr RPCError
	if err := json.Unmarshal(response["error"], &rpcErr); err != nil {
		t.Fatalf("decode approval error response: %v", err)
	}
	if rpcErr.Code != -32602 || len(response["result"]) != 0 {
		t.Fatalf("approval response = %#v", response)
	}
}

func TestStderrIsRedactedAndBounded(t *testing.T) {
	secret := "top-secret-value"
	transport := newMemoryTransport("Authorization: Bearer abcdefghijklmnopqrstuvwxyz\napi_key=" + secret + "\n")
	client := NewClient(transport, Options{StderrLimit: 1024, SensitiveValues: []string{secret}})

	deadline := time.Now().Add(time.Second)
	for client.Stderr() == "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	stderr := client.Stderr()
	if strings.Contains(stderr, secret) || strings.Contains(stderr, "abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("stderr leaked a secret: %q", stderr)
	}
	if !strings.Contains(stderr, "[redacted]") {
		t.Fatalf("stderr did not contain redaction marker: %q", stderr)
	}

	buffer := newBoundedBuffer(8)
	buffer.WriteString("0123456789")
	if got := buffer.String(); got != "23456789" {
		t.Fatalf("bounded buffer = %q", got)
	}
	transport.finish(nil)
}

func TestCloseClosesTransport(t *testing.T) {
	transport := newMemoryTransport("")
	transport.finishOnClose = true
	client := NewClient(transport, Options{})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := client.Close(ctx); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	transport.mu.Lock()
	closed := transport.closed
	transport.mu.Unlock()
	if !closed {
		t.Fatal("transport was not closed")
	}
}

func TestCloseTimeoutKillsAndReapsTransport(t *testing.T) {
	transport := newMemoryTransport("")
	client := NewClient(transport, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := client.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close() error = %v, want context.Canceled", err)
	}
	select {
	case <-client.Done():
	default:
		t.Fatal("Close() returned before the killed transport was reaped")
	}
	transport.mu.Lock()
	killed := transport.killed
	transport.mu.Unlock()
	if !killed {
		t.Fatal("Close() did not kill the transport after context cancellation")
	}
}

func TestCriticalNotificationsAreNotDroppedBehindDelta(t *testing.T) {
	transport := newMemoryTransport("")
	client := NewClient(transport, Options{EventBuffer: 1})
	if err := transport.send(map[string]any{
		"method": "item/agentMessage/delta",
		"params": map[string]any{"threadId": "thread-1", "turnId": "turn-1", "delta": "working"},
	}); err != nil {
		t.Fatal(err)
	}
	waitForEventQueueLength(t, client, 1)

	sendDone := make(chan error, 1)
	go func() {
		if err := transport.send(map[string]any{
			"method": "item/completed",
			"params": map[string]any{"threadId": "thread-1", "turnId": "turn-1", "item": map[string]any{"type": "agentMessage"}},
		}); err != nil {
			sendDone <- err
			return
		}
		sendDone <- transport.send(map[string]any{
			"method": "turn/completed",
			"params": map[string]any{"threadId": "thread-1", "turn": map[string]any{"id": "turn-1", "status": "completed"}},
		})
	}()

	if event := receiveEvent(t, client.Events()); event.Method != "item/agentMessage/delta" {
		t.Fatalf("first event method = %q", event.Method)
	}
	if event := receiveEvent(t, client.Events()); event.Method != "item/completed" {
		t.Fatalf("second event method = %q", event.Method)
	}
	if event := receiveEvent(t, client.Events()); event.Method != "turn/completed" {
		t.Fatalf("third event method = %q", event.Method)
	}
	if err := <-sendDone; err != nil {
		t.Fatal(err)
	}
	transport.finish(nil)
}

func TestPatchUpdatedNotificationIsNotDroppedBehindDelta(t *testing.T) {
	transport := newMemoryTransport("")
	client := NewClient(transport, Options{EventBuffer: 1})
	if err := transport.send(map[string]any{
		"method": "item/agentMessage/delta",
		"params": map[string]any{"threadId": "thread-1", "turnId": "turn-1", "delta": "working"},
	}); err != nil {
		t.Fatal(err)
	}
	waitForEventQueueLength(t, client, 1)

	sendDone := make(chan error, 1)
	go func() {
		sendDone <- transport.send(map[string]any{
			"method": "item/fileChange/patchUpdated",
			"params": map[string]any{
				"threadId": "thread-1",
				"turnId":   "turn-1",
				"itemId":   "item-1",
				"changes": []map[string]any{{
					"path": "inside.txt",
					"diff": "+visible",
					"kind": map[string]any{"type": "add"},
				}},
			},
		})
	}()

	if event := receiveEvent(t, client.Events()); event.Method != "item/agentMessage/delta" {
		t.Fatalf("first event method = %q", event.Method)
	}
	if event := receiveEvent(t, client.Events()); event.Method != "item/fileChange/patchUpdated" {
		t.Fatalf("second event method = %q", event.Method)
	}
	if err := <-sendDone; err != nil {
		t.Fatal(err)
	}
	transport.finish(nil)
}

func TestProcessExitClosesDoneBeforeReliableEventDelivery(t *testing.T) {
	transport := newMemoryTransport("")
	client := NewClient(transport, Options{EventBuffer: 1})
	if err := transport.send(map[string]any{
		"method": "item/agentMessage/delta",
		"params": map[string]any{"threadId": "thread-1", "turnId": "turn-1", "delta": "working"},
	}); err != nil {
		t.Fatal(err)
	}
	waitForEventQueueLength(t, client, 1)
	transport.finish(nil)

	select {
	case <-client.Done():
	case <-time.After(time.Second):
		t.Fatal("Done was blocked by a full event queue")
	}
	_ = receiveEvent(t, client.Events())
	if exit := receiveEvent(t, client.Events()); exit.Kind != EventProcessExit {
		t.Fatalf("terminal event kind = %q", exit.Kind)
	}
}

type memoryTransport struct {
	clientRead  *io.PipeReader
	serverWrite *io.PipeWriter
	serverRead  *bufio.Reader
	clientWrite *io.PipeWriter
	stderr      io.Reader

	finishOnce    sync.Once
	waitDone      chan struct{}
	waitErr       error
	finishOnClose bool
	mu            sync.Mutex
	closed        bool
	killed        bool
}

func newMemoryTransport(stderr string) *memoryTransport {
	clientRead, serverWrite := io.Pipe()
	serverReadPipe, clientWrite := io.Pipe()
	return &memoryTransport{
		clientRead:  clientRead,
		serverWrite: serverWrite,
		serverRead:  bufio.NewReader(serverReadPipe),
		clientWrite: clientWrite,
		stderr:      strings.NewReader(stderr),
		waitDone:    make(chan struct{}),
	}
}

func (t *memoryTransport) Read(p []byte) (int, error)  { return t.clientRead.Read(p) }
func (t *memoryTransport) Write(p []byte) (int, error) { return t.clientWrite.Write(p) }
func (t *memoryTransport) StderrReader() io.Reader     { return t.stderr }

func (t *memoryTransport) Close() error {
	t.mu.Lock()
	t.closed = true
	finish := t.finishOnClose
	t.mu.Unlock()
	_ = t.clientWrite.Close()
	if finish {
		t.finish(nil)
	}
	return nil
}

func (t *memoryTransport) Wait() error {
	<-t.waitDone
	return t.waitErr
}

func (t *memoryTransport) Kill() error {
	t.mu.Lock()
	t.killed = true
	t.mu.Unlock()
	t.finish(errors.New("killed"))
	return nil
}

func (t *memoryTransport) finish(err error) {
	t.finishOnce.Do(func() {
		t.waitErr = err
		_ = t.serverWrite.Close()
		close(t.waitDone)
	})
}

func (t *memoryTransport) readClientMessage() (map[string]json.RawMessage, error) {
	line, err := t.serverRead.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var message map[string]json.RawMessage
	if err := json.Unmarshal(line, &message); err != nil {
		return nil, err
	}
	return message, nil
}

func (t *memoryTransport) send(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = t.serverWrite.Write(data)
	return err
}

func (t *memoryTransport) respond(request map[string]json.RawMessage, result any) error {
	return t.send(map[string]any{"id": request["id"], "result": result})
}

func stringField(message map[string]json.RawMessage, key string) string {
	var value string
	_ = json.Unmarshal(message[key], &value)
	return value
}

func waitForEventQueueLength(t *testing.T, client *Client, length int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for len(client.events) != length && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := len(client.events); got != length {
		t.Fatalf("event queue length = %d, want %d", got, length)
	}
}

func receiveEvent(t *testing.T, events <-chan Event) Event {
	t.Helper()
	select {
	case event := <-events:
		return event
	case <-time.After(time.Second):
		t.Fatal("event was not delivered")
		return Event{}
	}
}
