package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/codex"
	"github.com/lianyorker/codex-feishu-bridge/internal/config"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	"github.com/lianyorker/codex-feishu-bridge/internal/store"
)

func TestPersistedFullAccessFallsBackWhenLocalOptInIsDisabled(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.Mode = config.CodexModeHost
	cfg.Codex.AllowFullAccess = false
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	service, err := NewService(context.Background(), cfg, state, newFakeCodex(), &fakeMessenger{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	session := domain.Session{PermissionMode: domain.PermissionFullAccess}
	profile := service.snapshotPermissions(session)
	if profile.Sandbox == "danger-full-access" || profile.Mode == domain.PermissionFullAccess {
		t.Fatalf("revoked Full Access snapshot = %+v", profile)
	}
	if got := service.currentPermissionMode(session); got == domain.PermissionFullAccess {
		t.Fatalf("revoked current mode = %q", got)
	}
}

func TestPermissionsCommandSendsCardAndSelectionUpdatesOriginalCard(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.Mode = config.CodexModeHost
	cfg.Codex.AllowFullAccess = true
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	messenger := newPermissionsTestMessenger()
	service, err := NewService(context.Background(), cfg, state, newFakeCodex(), messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	service.newID = func(string) (string, error) { return "permissions-card-1", nil }

	message := Message{
		EventID: "permissions-message-event", MessageID: "permissions-command-message", ChatID: "chat-1",
		SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "/permissions",
	}
	if err := service.HandleMessage(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	sent := messenger.permissionCardsSent()
	if len(sent) != 1 {
		t.Fatalf("permissions cards sent = %d, want 1", len(sent))
	}
	if sent[0].chatID != message.ChatID || sent[0].view.ID != "permissions-card-1" ||
		sent[0].view.Current != domain.PermissionManual || !sent[0].view.FullAccessAllowed {
		t.Fatalf("permissions card = %+v", sent[0])
	}
	session, ok := state.GetSession(message.ChatID, message.SenderOpenID)
	if !ok || session.PermissionsCardID != sent[0].view.ID || session.PermissionsCardMessageID != sent[0].messageID ||
		!session.PermissionsFullAccessAllowed {
		t.Fatalf("permissions card binding = %+v, ok=%v", session, ok)
	}

	result, err := service.HandleCardAction(context.Background(), CardAction{
		EventID: "permissions-card-action", ChatID: message.ChatID, MessageID: sent[0].messageID,
		OperatorOpenID: message.SenderOpenID, TaskID: sent[0].view.ID,
		Action: actionPermissions, Mode: domain.PermissionAutoReview,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ToastType != actionToastSuccess {
		t.Fatalf("card action result = %+v, want success", result)
	}
	session, ok = state.GetSession(message.ChatID, message.SenderOpenID)
	if !ok || session.PermissionMode != domain.PermissionAutoReview {
		t.Fatalf("session permission mode = %q, ok=%v", session.PermissionMode, ok)
	}
	updates := messenger.permissionCardsUpdated()
	if len(updates) != 1 || updates[0].messageID != sent[0].messageID ||
		updates[0].view.ID != sent[0].view.ID || updates[0].view.Current != domain.PermissionAutoReview {
		t.Fatalf("permissions card updates = %+v", updates)
	}
}

func TestPermissionsCardRejectsSupersededAndForgedBindings(t *testing.T) {
	cfg := testConfig(t)
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	messenger := newPermissionsTestMessenger()
	service, err := NewService(context.Background(), cfg, state, newFakeCodex(), messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	nextID := 0
	service.newID = func(string) (string, error) {
		nextID++
		return fmt.Sprintf("permissions-card-%d", nextID), nil
	}
	base := Message{MessageID: "permissions-command", ChatID: "chat-1", SenderOpenID: "ou_allowed", ChatType: "p2p", Text: "/permissions"}
	for index := 1; index <= 2; index++ {
		message := base
		message.EventID = fmt.Sprintf("permissions-message-event-%d", index)
		message.MessageID = fmt.Sprintf("permissions-command-%d", index)
		if err := service.HandleMessage(context.Background(), message); err != nil {
			t.Fatal(err)
		}
	}
	sent := messenger.permissionCardsSent()
	if len(sent) != 2 {
		t.Fatalf("permissions cards sent = %d, want 2", len(sent))
	}

	tests := []struct {
		name      string
		eventID   string
		cardID    string
		messageID string
	}{
		{name: "superseded card", eventID: "old-card-action", cardID: sent[0].view.ID, messageID: sent[0].messageID},
		{name: "forged message binding", eventID: "forged-card-action", cardID: sent[1].view.ID, messageID: "forged-message-id"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := service.HandleCardAction(context.Background(), CardAction{
				EventID: test.eventID, ChatID: base.ChatID, MessageID: test.messageID,
				OperatorOpenID: base.SenderOpenID, TaskID: test.cardID,
				Action: actionPermissions, Mode: domain.PermissionUnattended,
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.ToastType != actionToastWarning {
				t.Fatalf("card action result = %+v, want warning", result)
			}
		})
	}
	if updates := messenger.permissionCardsUpdated(); len(updates) != 0 {
		t.Fatalf("rejected cards produced updates: %+v", updates)
	}
	session, ok := state.GetSession(base.ChatID, base.SenderOpenID)
	if !ok || session.PermissionMode != "" || session.PermissionsCardID != sent[1].view.ID {
		t.Fatalf("session changed by rejected card = %+v, ok=%v", session, ok)
	}
}

func TestPermissionsFullAccessRequiresHostOptInAndPrivateChat(t *testing.T) {
	tests := []struct {
		name      string
		mode      string
		optedIn   bool
		chatType  string
		wantAllow bool
	}{
		{name: "host opted in private", mode: config.CodexModeHost, optedIn: true, chatType: "p2p", wantAllow: true},
		{name: "host not opted in", mode: config.CodexModeHost, optedIn: false, chatType: "p2p"},
		{name: "isolated opted in", mode: config.CodexModeIsolated, optedIn: true, chatType: "p2p"},
		{name: "host opted in group", mode: config.CodexModeHost, optedIn: true, chatType: "group"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.Codex.Mode = test.mode
			cfg.Codex.AllowFullAccess = test.optedIn
			state, err := store.Open(t.TempDir(), store.Options{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = state.Close() })
			messenger := newPermissionsTestMessenger()
			service, err := NewService(context.Background(), cfg, state, newFakeCodex(), messenger, slog.Default())
			if err != nil {
				t.Fatal(err)
			}
			nextID := 0
			service.newID = func(string) (string, error) {
				nextID++
				return fmt.Sprintf("permissions-card-%d", nextID), nil
			}
			message := Message{MessageID: "permissions-command", ChatID: "chat-1", SenderOpenID: "ou_allowed", ChatType: test.chatType}
			if err := service.handlePermissions(context.Background(), message, ""); err != nil {
				t.Fatal(err)
			}
			sent := messenger.permissionCardsSent()
			if len(sent) != 1 || sent[0].view.FullAccessAllowed != test.wantAllow {
				t.Fatalf("FullAccessAllowed = %v, want %v (cards=%+v)", len(sent) == 1 && sent[0].view.FullAccessAllowed, test.wantAllow, sent)
			}

			if err := service.handlePermissions(context.Background(), message, "full-access"); err != nil {
				t.Fatal(err)
			}
			session, ok := state.GetSession(message.ChatID, message.SenderOpenID)
			if !ok {
				t.Fatal("permissions session was not created")
			}
			if test.wantAllow {
				if session.PermissionMode != domain.PermissionFullAccess || len(messenger.permissionCardsSent()) != 2 {
					t.Fatalf("allowed Full Access was not selected: session=%+v cards=%+v", session, messenger.permissionCardsSent())
				}
			} else if session.PermissionMode == domain.PermissionFullAccess || len(messenger.permissionCardsSent()) != 1 || len(messenger.replyTexts()) != 1 {
				t.Fatalf("disallowed Full Access changed state: session=%+v cards=%+v replies=%+v", session, messenger.permissionCardsSent(), messenger.replyTexts())
			}
		})
	}
}

func TestTaskPermissionSnapshotSurvivesLaterSessionSwitch(t *testing.T) {
	cfg := testConfig(t)
	cfg.Codex.Mode = config.CodexModeHost
	cfg.Codex.AllowFullAccess = true
	state, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	now := time.Now().UTC()
	session := domain.Session{
		ChatID: "chat-1", RequesterOpenID: "ou_allowed", Workspace: cfg.DefaultWorkspace,
		PermissionMode: domain.PermissionFullAccess, UpdatedAt: now,
	}
	if err := state.SaveSession(session); err != nil {
		t.Fatal(err)
	}
	client := newBlockingPermissionsCodex()
	messenger := newPermissionsTestMessenger()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	service, err := NewService(ctx, cfg, state, client, messenger, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	service.newID = func(string) (string, error) { return "permissions-switch-card", nil }
	go func() { _ = service.Run(ctx) }()

	taskMessage := Message{
		EventID: "full-access-task-event", MessageID: "full-access-task-message", ChatID: session.ChatID,
		SenderOpenID: session.RequesterOpenID, ChatType: "p2p", Text: "run with the accepted permissions",
	}
	if err := service.HandleMessage(ctx, taskMessage); err != nil {
		t.Fatal(err)
	}
	select {
	case <-client.threadEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("ThreadStart was not reached")
	}
	taskID := stableID("task", taskMessage.EventID)
	assertTaskPermissions(t, state, taskID, domain.PermissionFullAccess, "danger-full-access", "never", "user")

	if err := service.HandleMessage(ctx, Message{
		EventID: "manual-permissions-event", MessageID: "manual-permissions-message", ChatID: session.ChatID,
		SenderOpenID: session.RequesterOpenID, ChatType: "p2p", Text: "/permissions manual",
	}); err != nil {
		t.Fatal(err)
	}
	updatedSession, ok := state.GetSession(session.ChatID, session.RequesterOpenID)
	if !ok || updatedSession.PermissionMode != domain.PermissionManual || updatedSession.ActiveTaskID != taskID {
		t.Fatalf("session after permission switch = %+v, ok=%v", updatedSession, ok)
	}
	permissionCards := messenger.permissionCardsSent()
	if len(permissionCards) != 1 || !permissionCards[0].view.HasActiveTask || permissionCards[0].view.Current != domain.PermissionManual {
		t.Fatalf("active-task permissions card = %+v", permissionCards)
	}
	assertTaskPermissions(t, state, taskID, domain.PermissionFullAccess, "danger-full-access", "never", "user")

	close(client.releaseThread)
	waitFor(t, func() bool {
		task, exists := state.GetTask(taskID)
		return exists && task.TurnID != ""
	})
	threadParams := client.threadStartParams()
	if threadParams.Sandbox != "danger-full-access" || threadParams.ApprovalPolicy != "never" || threadParams.ApprovalsReviewer != codex.ApprovalsReviewerUser {
		t.Fatalf("ThreadStart permissions = %+v", threadParams)
	}
	turnParams := client.turnParams()
	if turnParams.ApprovalPolicy != "never" || turnParams.ApprovalsReviewer != codex.ApprovalsReviewerUser || sandboxPolicyType(turnParams.SandboxPolicy) != "dangerFullAccess" {
		t.Fatalf("TurnStart permissions = %+v", turnParams)
	}
	assertTaskPermissions(t, state, taskID, domain.PermissionFullAccess, "danger-full-access", "never", "user")

	client.events <- codex.Event{Kind: codex.EventNotification, Method: "turn/completed", Params: rawJSON(t, map[string]any{
		"threadId": "thread-1", "turn": map[string]any{"id": "turn-1", "status": "completed"},
	})}
	waitFor(t, func() bool {
		task, exists := state.GetTask(taskID)
		return exists && task.Status == domain.TaskCompleted
	})
}

func assertTaskPermissions(t *testing.T, state *store.Store, taskID string, mode domain.PermissionMode, sandbox, policy, reviewer string) {
	t.Helper()
	task, ok := state.GetTask(taskID)
	if !ok {
		t.Fatalf("task %q was not persisted", taskID)
	}
	if task.PermissionMode != mode || task.Sandbox != sandbox || task.ApprovalPolicy != policy || task.ApprovalsReviewer != reviewer {
		t.Fatalf("task permissions = mode %q, sandbox %q, policy %q, reviewer %q", task.PermissionMode, task.Sandbox, task.ApprovalPolicy, task.ApprovalsReviewer)
	}
}

type permissionsCardSend struct {
	chatID    string
	messageID string
	view      domain.PermissionsView
}

type permissionsCardUpdate struct {
	messageID string
	view      domain.PermissionsView
}

type permissionsTestMessenger struct {
	*fakeMessenger
	permissionsMu sync.Mutex
	sends         []permissionsCardSend
	cardUpdates   []permissionsCardUpdate
}

func newPermissionsTestMessenger() *permissionsTestMessenger {
	return &permissionsTestMessenger{fakeMessenger: &fakeMessenger{}}
}

func (m *permissionsTestMessenger) SendPermissionsCard(_ context.Context, chatID string, view domain.PermissionsView) (string, error) {
	m.permissionsMu.Lock()
	defer m.permissionsMu.Unlock()
	messageID := "permissions-message-" + view.ID
	m.sends = append(m.sends, permissionsCardSend{chatID: chatID, messageID: messageID, view: view})
	return messageID, nil
}

func (m *permissionsTestMessenger) UpdatePermissionsCard(_ context.Context, messageID string, view domain.PermissionsView) error {
	m.permissionsMu.Lock()
	defer m.permissionsMu.Unlock()
	m.cardUpdates = append(m.cardUpdates, permissionsCardUpdate{messageID: messageID, view: view})
	return nil
}

func (m *permissionsTestMessenger) permissionCardsSent() []permissionsCardSend {
	m.permissionsMu.Lock()
	defer m.permissionsMu.Unlock()
	return append([]permissionsCardSend(nil), m.sends...)
}

func (m *permissionsTestMessenger) permissionCardsUpdated() []permissionsCardUpdate {
	m.permissionsMu.Lock()
	defer m.permissionsMu.Unlock()
	return append([]permissionsCardUpdate(nil), m.cardUpdates...)
}

func (m *permissionsTestMessenger) replyTexts() []string {
	m.fakeMessenger.mu.Lock()
	defer m.fakeMessenger.mu.Unlock()
	return append([]string(nil), m.fakeMessenger.replies...)
}

type blockingPermissionsCodex struct {
	*fakeCodex
	threadEntered chan struct{}
	releaseThread chan struct{}
	enterOnce     sync.Once
}

func newBlockingPermissionsCodex() *blockingPermissionsCodex {
	return &blockingPermissionsCodex{
		fakeCodex:     newFakeCodex(),
		threadEntered: make(chan struct{}),
		releaseThread: make(chan struct{}),
	}
}

func (f *blockingPermissionsCodex) ThreadStart(ctx context.Context, params codex.ThreadStartParams) (codex.Thread, error) {
	f.mu.Lock()
	f.lastThread = params
	f.threadStarts++
	threadID := fmt.Sprintf("thread-%d", f.threadStarts)
	f.mu.Unlock()
	f.enterOnce.Do(func() { close(f.threadEntered) })
	select {
	case <-f.releaseThread:
		return codex.Thread{ID: threadID}, nil
	case <-ctx.Done():
		return codex.Thread{}, ctx.Err()
	}
}
