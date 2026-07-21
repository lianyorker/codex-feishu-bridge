package bridgeipc_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/bridge"
	"github.com/lianyorker/codex-feishu-bridge/internal/bridgeipc"
	gatewayipc "github.com/lianyorker/codex-feishu-bridge/internal/bridgeipc/gateway"
	workeripc "github.com/lianyorker/codex-feishu-bridge/internal/bridgeipc/worker"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	"github.com/lianyorker/codex-feishu-bridge/internal/feishu"
	"github.com/lianyorker/codex-feishu-bridge/internal/ipc"
)

func TestGatewayWorkerBusinessRPC(t *testing.T) {
	gatewayPeer, workerPeer := newPeerPair(t)
	service := &workerServiceStub{actionResult: bridge.ActionResult{Message: "denied", ToastType: "error"}}
	workerHandlers, err := workeripc.NewHandlers(service, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := workerHandlers.Register(workerPeer); err != nil {
		t.Fatal(err)
	}
	workerHandlers.SetReady(true)
	messengerAPI := &messengerStub{image: []byte("image-data")}
	if err := gatewayipc.RegisterHandlers(gatewayPeer, messengerAPI); err != nil {
		t.Fatal(err)
	}
	ready, err := gatewayipc.RegisterReadyHandler(gatewayPeer)
	if err != nil {
		t.Fatal(err)
	}
	startPeerPair(t, gatewayPeer, workerPeer)

	remoteHandler, err := gatewayipc.NewRemoteHandler(gatewayPeer)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	message := feishu.MessageEvent{
		EventID: "event-1", MessageID: "message-1", ChatID: "chat-1", SenderOpenID: "user-1",
		ChatType: "p2p", MessageType: "text", Text: "run tests",
	}
	if err := remoteHandler.HandleMessage(ctx, message); err != nil {
		t.Fatal(err)
	}
	service.mu.Lock()
	gotMessage := service.message
	service.mu.Unlock()
	if gotMessage.EventID != message.EventID || gotMessage.Text != message.Text || gotMessage.SenderOpenID != message.SenderOpenID {
		t.Fatalf("worker message = %+v", gotMessage)
	}
	actionResult, err := remoteHandler.HandleCardAction(ctx, feishu.CardAction{
		EventID: "action-1", SenderOpenID: "user-1", ChatID: "chat-1", MessageID: "card-1",
		TaskID: "task-1", ApprovalID: "approval-1", Action: "approve",
	})
	if err != nil || actionResult.Toast != "denied" || actionResult.ToastType != "error" {
		t.Fatalf("card action = %+v, %v", actionResult, err)
	}
	if _, err := remoteHandler.HandleCardAction(ctx, feishu.CardAction{
		EventID: "action-permissions", SenderOpenID: "user-1", ChatID: "chat-1", MessageID: "card-permissions",
		TaskID: "permissions-1", Action: feishu.ActionPermissions, Mode: domain.PermissionUnattended,
	}); err != nil {
		t.Fatal(err)
	}
	service.mu.Lock()
	permissionAction := service.action
	service.mu.Unlock()
	if permissionAction.Mode != domain.PermissionUnattended {
		t.Fatalf("permission action mode = %q", permissionAction.Mode)
	}

	remoteMessenger := &workeripc.RemoteMessenger{}
	if err := remoteMessenger.Bind(workerPeer); err != nil {
		t.Fatal(err)
	}
	if err := remoteMessenger.ReplyText(ctx, "message-1", "reply"); err != nil {
		t.Fatal(err)
	}
	if err := remoteMessenger.SendText(ctx, "chat-1", "notification-1", "task completed"); err != nil {
		t.Fatal(err)
	}
	messengerAPI.mu.Lock()
	textMessages := append([]string(nil), messengerAPI.textMessages...)
	messengerAPI.mu.Unlock()
	if len(textMessages) != 1 || textMessages[0] != "chat-1:notification-1:task completed" {
		t.Fatalf("text message IPC calls = %+v", textMessages)
	}
	view := domain.TaskView{Task: domain.Task{ID: "task-1", ChatID: "chat-1", Status: domain.TaskRunning}}
	messageID, err := remoteMessenger.SendTaskCard(ctx, "chat-1", view)
	if err != nil || messageID != "card-task-1" {
		t.Fatalf("SendTaskCard() = %q, %v", messageID, err)
	}
	if err := remoteMessenger.UpdateTaskCard(ctx, messageID, view); err != nil {
		t.Fatal(err)
	}
	resumeView := domain.ResumeView{
		ID: "resume-1", Workspace: "main",
		Options: []domain.ResumeOption{{TaskID: "task-1", Prompt: "continue", Status: domain.TaskCompleted}},
	}
	resumeMessageID, err := remoteMessenger.SendResumeCard(ctx, "chat-1", resumeView)
	if err != nil || resumeMessageID != "resume-card-resume-1" {
		t.Fatalf("SendResumeCard() = %q, %v", resumeMessageID, err)
	}
	messengerAPI.mu.Lock()
	resumeCalls := append([]domain.ResumeView(nil), messengerAPI.resumes...)
	messengerAPI.mu.Unlock()
	if len(resumeCalls) != 1 || resumeCalls[0].ID != resumeView.ID || resumeCalls[0].Options[0].TaskID != "task-1" {
		t.Fatalf("resume IPC calls = %+v", resumeCalls)
	}
	taskListView := domain.TaskListView{
		ID: "tasks-1", Mode: "active", Page: 1, TotalPages: 1,
		Options: []domain.TaskListOption{{TaskID: "task-1", Title: "run tests", Workspace: "main", Status: domain.TaskRunning}},
	}
	taskListMessageID, err := remoteMessenger.SendTaskListCard(ctx, "chat-1", taskListView)
	if err != nil || taskListMessageID != "task-list-card-tasks-1" {
		t.Fatalf("SendTaskListCard() = %q, %v", taskListMessageID, err)
	}
	messengerAPI.mu.Lock()
	taskListCalls := append([]domain.TaskListView(nil), messengerAPI.taskLists...)
	messengerAPI.mu.Unlock()
	if len(taskListCalls) != 1 || taskListCalls[0].ID != taskListView.ID || taskListCalls[0].Options[0].TaskID != "task-1" {
		t.Fatalf("task list IPC calls = %+v", taskListCalls)
	}
	updatedTaskListView := domain.TaskListView{
		ID: "tasks-1", Mode: "all", Page: 1, TotalPages: 1,
		Options: []domain.TaskListOption{{TaskID: "task-1", Title: "run tests", Workspace: "main", Status: domain.TaskCompleted}},
	}
	if err := remoteMessenger.UpdateTaskListCard(ctx, taskListMessageID, updatedTaskListView); err != nil {
		t.Fatal(err)
	}
	messengerAPI.mu.Lock()
	taskListUpdateIDs := append([]string(nil), messengerAPI.taskListUpdateIDs...)
	taskListUpdates := append([]domain.TaskListView(nil), messengerAPI.taskListUpdates...)
	messengerAPI.mu.Unlock()
	if len(taskListUpdates) != 1 || taskListUpdateIDs[0] != taskListMessageID ||
		taskListUpdates[0].ID != updatedTaskListView.ID || taskListUpdates[0].Options[0].Status != domain.TaskCompleted {
		t.Fatalf("task list update IPC calls = IDs %+v, views %+v", taskListUpdateIDs, taskListUpdates)
	}
	permissionsView := domain.PermissionsView{
		ID: "permissions-1", Current: domain.PermissionManual, FullAccessAllowed: true,
	}
	permissionsMessageID, err := remoteMessenger.SendPermissionsCard(ctx, "chat-1", permissionsView)
	if err != nil || permissionsMessageID != "permissions-card-permissions-1" {
		t.Fatalf("SendPermissionsCard() = %q, %v", permissionsMessageID, err)
	}
	permissionsView.Current = domain.PermissionFullAccess
	if err := remoteMessenger.UpdatePermissionsCard(ctx, permissionsMessageID, permissionsView); err != nil {
		t.Fatal(err)
	}
	messengerAPI.mu.Lock()
	permissionsCalls := append([]domain.PermissionsView(nil), messengerAPI.permissions...)
	permissionsUpdateIDs := append([]string(nil), messengerAPI.permissionsUpdateIDs...)
	permissionsUpdates := append([]domain.PermissionsView(nil), messengerAPI.permissionsUpdates...)
	messengerAPI.mu.Unlock()
	if len(permissionsCalls) != 1 || permissionsCalls[0].ID != "permissions-1" ||
		len(permissionsUpdates) != 1 || permissionsUpdateIDs[0] != permissionsMessageID ||
		permissionsUpdates[0].Current != domain.PermissionFullAccess {
		t.Fatalf("permissions IPC calls = sends %+v, update IDs %+v, updates %+v", permissionsCalls, permissionsUpdateIDs, permissionsUpdates)
	}
	image, err := remoteMessenger.DownloadImage(ctx, "message-1", "image-1", 1024)
	if err != nil || string(image) != "image-data" {
		t.Fatalf("DownloadImage() = %q, %v", image, err)
	}
	if err := workeripc.NotifyReady(ctx, workerPeer, "0.4.0"); err != nil {
		t.Fatal(err)
	}
	select {
	case info := <-ready:
		if info.ProtocolVersion != bridgeipc.ProtocolVersion || info.WorkerVersion != "0.4.0" {
			t.Fatalf("ready info = %+v", info)
		}
	case <-ctx.Done():
		t.Fatal("worker.ready was not delivered")
	}
}

func TestProtocolVersionIncludesPermissionsCards(t *testing.T) {
	if bridgeipc.ProtocolVersion != 6 {
		t.Fatalf("ProtocolVersion = %d, want 6", bridgeipc.ProtocolVersion)
	}
}

func TestGatewayReadyRejectsPreviousProtocol(t *testing.T) {
	gatewayPeer, workerPeer := newPeerPair(t)
	if _, err := gatewayipc.RegisterReadyHandler(gatewayPeer); err != nil {
		t.Fatal(err)
	}
	startPeerPair(t, gatewayPeer, workerPeer)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := workerPeer.Call(ctx, bridgeipc.MethodWorkerReady, bridgeipc.IdempotencyKey("test-ready", "v2"), bridgeipc.ReadyInfo{
		ProtocolVersion: bridgeipc.ProtocolVersion - 1,
		WorkerVersion:   "0.4.1",
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "worker ready protocol is incompatible") {
		t.Fatalf("previous protocol ready error = %v", err)
	}
}

func TestWorkerRejectsEventsUntilReady(t *testing.T) {
	gatewayPeer, workerPeer := newPeerPair(t)
	service := &workerServiceStub{}
	handlers, _ := workeripc.NewHandlers(service, discardLogger())
	if err := handlers.Register(workerPeer); err != nil {
		t.Fatal(err)
	}
	startPeerPair(t, gatewayPeer, workerPeer)
	remote, _ := gatewayipc.NewRemoteHandler(gatewayPeer)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := remote.HandleMessage(ctx, feishu.MessageEvent{EventID: "event-before-ready"})
	if err == nil || !strings.Contains(err.Error(), "worker is not ready") {
		t.Fatalf("pre-ready event error = %v", err)
	}
}

func TestWorkerErrorsDoNotLeakPathsToGateway(t *testing.T) {
	gatewayPeer, workerPeer := newPeerPair(t)
	service := &workerServiceStub{messageErr: errors.New(`open D:\secret-workspace\state.json: access denied`)}
	handlers, _ := workeripc.NewHandlers(service, discardLogger())
	_ = handlers.Register(workerPeer)
	handlers.SetReady(true)
	startPeerPair(t, gatewayPeer, workerPeer)
	remote, _ := gatewayipc.NewRemoteHandler(gatewayPeer)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := remote.HandleMessage(ctx, feishu.MessageEvent{EventID: "event-error"})
	if err == nil || strings.Contains(err.Error(), "secret-workspace") || !strings.Contains(err.Error(), "worker failed to handle message") {
		t.Fatalf("gateway error = %v", err)
	}
}

func TestWorkerReadyRequiresGatewayAcknowledgement(t *testing.T) {
	gatewayPeer, workerPeer := newPeerPair(t)
	if err := gatewayPeer.Handle(bridgeipc.MethodWorkerReady, func(context.Context, ipc.Request) (any, error) {
		return nil, errors.New("incompatible worker protocol")
	}); err != nil {
		t.Fatal(err)
	}
	startPeerPair(t, gatewayPeer, workerPeer)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := workeripc.NotifyReady(ctx, workerPeer, "0.4.0")
	if err == nil || !strings.Contains(err.Error(), "incompatible worker protocol") {
		t.Fatalf("NotifyReady() error = %v", err)
	}
}

func TestRemoteMessengerRejectsInvalidImagePayload(t *testing.T) {
	gatewayPeer, workerPeer := newPeerPair(t)
	messengerAPI := &messengerStub{image: []byte("too large")}
	if err := gatewayipc.RegisterHandlers(gatewayPeer, messengerAPI); err != nil {
		t.Fatal(err)
	}
	startPeerPair(t, gatewayPeer, workerPeer)
	remote := &workeripc.RemoteMessenger{}
	_ = remote.Bind(workerPeer)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := remote.DownloadImage(ctx, "message", "image", 2); err == nil {
		t.Fatal("oversized gateway image was accepted")
	}
}

func newPeerPair(t *testing.T) (*ipc.Peer, *ipc.Peer) {
	t.Helper()
	gatewayConn, workerConn := net.Pipe()
	gatewayPeer, err := ipc.NewPeer(gatewayConn, 8)
	if err != nil {
		t.Fatal(err)
	}
	workerPeer, err := ipc.NewPeer(workerConn, 8)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = gatewayPeer.Close()
		_ = workerPeer.Close()
	})
	return gatewayPeer, workerPeer
}

func startPeerPair(t *testing.T, gatewayPeer, workerPeer *ipc.Peer) {
	t.Helper()
	ctx := context.Background()
	if err := gatewayPeer.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := workerPeer.Start(ctx); err != nil {
		t.Fatal(err)
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type workerServiceStub struct {
	mu           sync.Mutex
	message      bridge.Message
	action       bridge.CardAction
	messageErr   error
	actionResult bridge.ActionResult
	actionErr    error
}

func (s *workerServiceStub) HandleMessage(_ context.Context, message bridge.Message) error {
	s.mu.Lock()
	s.message = message
	s.mu.Unlock()
	return s.messageErr
}

func (s *workerServiceStub) HandleCardAction(_ context.Context, action bridge.CardAction) (bridge.ActionResult, error) {
	s.mu.Lock()
	s.action = action
	s.mu.Unlock()
	return s.actionResult, s.actionErr
}

type messengerStub struct {
	mu                   sync.Mutex
	replies              []string
	textMessages         []string
	views                []domain.TaskView
	resumes              []domain.ResumeView
	taskLists            []domain.TaskListView
	taskListUpdateIDs    []string
	taskListUpdates      []domain.TaskListView
	permissions          []domain.PermissionsView
	permissionsUpdateIDs []string
	permissionsUpdates   []domain.PermissionsView
	image                []byte
}

func (m *messengerStub) ReplyText(_ context.Context, messageID, text string) error {
	m.mu.Lock()
	m.replies = append(m.replies, messageID+":"+text)
	m.mu.Unlock()
	return nil
}

func (m *messengerStub) SendText(_ context.Context, chatID, notificationID, text string) error {
	m.mu.Lock()
	m.textMessages = append(m.textMessages, chatID+":"+notificationID+":"+text)
	m.mu.Unlock()
	return nil
}

func (m *messengerStub) SendTaskCard(_ context.Context, _ string, view domain.TaskView) (string, error) {
	m.mu.Lock()
	m.views = append(m.views, view)
	m.mu.Unlock()
	return "card-" + view.Task.ID, nil
}

func (m *messengerStub) SendResumeCard(_ context.Context, _ string, view domain.ResumeView) (string, error) {
	m.mu.Lock()
	m.resumes = append(m.resumes, view)
	m.mu.Unlock()
	return "resume-card-" + view.ID, nil
}

func (m *messengerStub) SendTaskListCard(_ context.Context, _ string, view domain.TaskListView) (string, error) {
	m.mu.Lock()
	m.taskLists = append(m.taskLists, view)
	m.mu.Unlock()
	return "task-list-card-" + view.ID, nil
}

func (m *messengerStub) SendPermissionsCard(_ context.Context, _ string, view domain.PermissionsView) (string, error) {
	m.mu.Lock()
	m.permissions = append(m.permissions, view)
	m.mu.Unlock()
	return "permissions-card-" + view.ID, nil
}

func (m *messengerStub) UpdateTaskCard(_ context.Context, _ string, view domain.TaskView) error {
	m.mu.Lock()
	m.views = append(m.views, view)
	m.mu.Unlock()
	return nil
}

func (m *messengerStub) UpdateTaskListCard(_ context.Context, messageID string, view domain.TaskListView) error {
	m.mu.Lock()
	m.taskListUpdateIDs = append(m.taskListUpdateIDs, messageID)
	m.taskListUpdates = append(m.taskListUpdates, view)
	m.mu.Unlock()
	return nil
}

func (m *messengerStub) UpdatePermissionsCard(_ context.Context, messageID string, view domain.PermissionsView) error {
	m.mu.Lock()
	m.permissionsUpdateIDs = append(m.permissionsUpdateIDs, messageID)
	m.permissionsUpdates = append(m.permissionsUpdates, view)
	m.mu.Unlock()
	return nil
}

func (m *messengerStub) DownloadImage(_ context.Context, _, _ string, _ int64) ([]byte, error) {
	return append([]byte(nil), m.image...), nil
}
