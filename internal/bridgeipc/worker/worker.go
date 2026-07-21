package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lianyorker/codex-feishu-bridge/internal/bridge"
	"github.com/lianyorker/codex-feishu-bridge/internal/bridgeipc"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	"github.com/lianyorker/codex-feishu-bridge/internal/ipc"
)

type Service interface {
	HandleMessage(context.Context, bridge.Message) error
	HandleCardAction(context.Context, bridge.CardAction) (bridge.ActionResult, error)
}

type Handlers struct {
	service Service
	logger  *slog.Logger
	ready   atomic.Bool
}

func NewHandlers(service Service, logger *slog.Logger) (*Handlers, error) {
	if service == nil {
		return nil, errors.New("worker bridge service is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{service: service, logger: logger}, nil
}

func (h *Handlers) Register(peer *ipc.Peer) error {
	if peer == nil {
		return errors.New("worker IPC peer is required")
	}
	if err := peer.Handle(bridgeipc.MethodBridgeMessage, h.handleMessage); err != nil {
		return err
	}
	return peer.Handle(bridgeipc.MethodBridgeCardAction, h.handleCardAction)
}

func (h *Handlers) SetReady(ready bool) { h.ready.Store(ready) }

func (h *Handlers) handleMessage(ctx context.Context, request ipc.Request) (any, error) {
	if !h.ready.Load() {
		return nil, errors.New("worker is not ready")
	}
	var params bridgeipc.MessageParams
	if err := bridgeipc.DecodeParams(request.Params, &params); err != nil {
		return nil, err
	}
	err := h.service.HandleMessage(ctx, bridge.Message{
		EventID: params.EventID, MessageID: params.MessageID, ChatID: params.ChatID,
		SenderOpenID: params.SenderOpenID, ChatType: params.ChatType, MessageType: params.MessageType,
		Text: params.Text, ImageKey: params.ImageKey, Mentioned: params.Mentioned,
	})
	if err != nil {
		h.logger.Error("handle gateway message", "error", err.Error())
		return nil, errors.New("worker failed to handle message")
	}
	return struct{}{}, nil
}

func (h *Handlers) handleCardAction(ctx context.Context, request ipc.Request) (any, error) {
	if !h.ready.Load() {
		return nil, errors.New("worker is not ready")
	}
	var params bridgeipc.CardActionParams
	if err := bridgeipc.DecodeParams(request.Params, &params); err != nil {
		return nil, err
	}
	result, err := h.service.HandleCardAction(ctx, bridge.CardAction{
		EventID: params.EventID, ChatID: params.ChatID, MessageID: params.MessageID,
		OperatorOpenID: params.OperatorOpenID, TaskID: params.TaskID, ApprovalID: params.ApprovalID,
		QuestionID: params.QuestionID, OptionIndex: params.OptionIndex, Action: params.Action,
		Mode: params.Mode,
	})
	if err != nil {
		h.logger.Error("handle gateway card action", "error", err.Error())
		return nil, errors.New("worker failed to handle card action")
	}
	return bridgeipc.ActionResult{Message: result.Message, ToastType: result.ToastType}, nil
}

type RemoteMessenger struct {
	mu   sync.RWMutex
	peer *ipc.Peer
}

func (m *RemoteMessenger) Bind(peer *ipc.Peer) error {
	if peer == nil {
		return errors.New("messenger IPC peer is required")
	}
	m.mu.Lock()
	m.peer = peer
	m.mu.Unlock()
	return nil
}

func (m *RemoteMessenger) Unbind(peer *ipc.Peer) {
	m.mu.Lock()
	if m.peer == peer {
		m.peer = nil
	}
	m.mu.Unlock()
}

func (m *RemoteMessenger) ReplyText(ctx context.Context, messageID, text string) error {
	peer, err := m.currentPeer()
	if err != nil {
		return err
	}
	params := bridgeipc.ReplyTextParams{MessageID: messageID, Text: text}
	return peer.Call(ctx, bridgeipc.MethodFeishuReplyText, bridgeipc.IdempotencyKey("reply", messageID, text), params, nil)
}

func (m *RemoteMessenger) SendText(ctx context.Context, chatID, notificationID, text string) error {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return errors.New("text message chat ID is required")
	}
	notificationID = strings.TrimSpace(notificationID)
	if notificationID == "" {
		return errors.New("text message notification ID is required")
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("text message text is required")
	}
	peer, err := m.currentPeer()
	if err != nil {
		return err
	}
	params := bridgeipc.SendTextParams{ChatID: chatID, NotificationID: notificationID, Text: text}
	return peer.Call(ctx, bridgeipc.MethodFeishuSendText, bridgeipc.IdempotencyKey("send-text", chatID, notificationID), params, nil)
}

func (m *RemoteMessenger) SendTaskCard(ctx context.Context, chatID string, view domain.TaskView) (string, error) {
	peer, err := m.currentPeer()
	if err != nil {
		return "", err
	}
	params := bridgeipc.SendCardParams{ChatID: chatID, View: view}
	var result bridgeipc.SendCardResult
	if err := peer.Call(ctx, bridgeipc.MethodFeishuSendCard, bridgeipc.IdempotencyKey("send-card", chatID, view.Task.ID), params, &result); err != nil {
		return "", err
	}
	if strings.TrimSpace(result.MessageID) == "" {
		return "", errors.New("gateway returned an empty card message ID")
	}
	return result.MessageID, nil
}

func (m *RemoteMessenger) SendResumeCard(ctx context.Context, chatID string, view domain.ResumeView) (string, error) {
	peer, err := m.currentPeer()
	if err != nil {
		return "", err
	}
	params := bridgeipc.SendResumeCardParams{ChatID: chatID, View: view}
	var result bridgeipc.SendCardResult
	if err := peer.Call(ctx, bridgeipc.MethodFeishuResumeCard, bridgeipc.IdempotencyKey("send-resume-card", chatID, view.ID), params, &result); err != nil {
		return "", err
	}
	if strings.TrimSpace(result.MessageID) == "" {
		return "", errors.New("gateway returned an empty resume card message ID")
	}
	return result.MessageID, nil
}

func (m *RemoteMessenger) SendTaskListCard(ctx context.Context, chatID string, view domain.TaskListView) (string, error) {
	peer, err := m.currentPeer()
	if err != nil {
		return "", err
	}
	params := bridgeipc.SendTaskListCardParams{ChatID: chatID, View: view}
	var result bridgeipc.SendCardResult
	if err := peer.Call(ctx, bridgeipc.MethodFeishuTaskList, bridgeipc.IdempotencyKey("send-task-list-card", chatID, view.ID), params, &result); err != nil {
		return "", err
	}
	if strings.TrimSpace(result.MessageID) == "" {
		return "", errors.New("gateway returned an empty task list card message ID")
	}
	return result.MessageID, nil
}

func (m *RemoteMessenger) SendPermissionsCard(ctx context.Context, chatID string, view domain.PermissionsView) (string, error) {
	peer, err := m.currentPeer()
	if err != nil {
		return "", err
	}
	params := bridgeipc.SendPermissionsCardParams{ChatID: chatID, View: view}
	var result bridgeipc.SendCardResult
	if err := peer.Call(ctx, bridgeipc.MethodFeishuPermissions, bridgeipc.IdempotencyKey("send-permissions-card", chatID, view.ID), params, &result); err != nil {
		return "", err
	}
	if strings.TrimSpace(result.MessageID) == "" {
		return "", errors.New("gateway returned an empty permissions card message ID")
	}
	return result.MessageID, nil
}

func (m *RemoteMessenger) UpdateTaskCard(ctx context.Context, messageID string, view domain.TaskView) error {
	peer, err := m.currentPeer()
	if err != nil {
		return err
	}
	params := bridgeipc.UpdateCardParams{MessageID: messageID, View: view}
	encoded, err := json.Marshal(view)
	if err != nil {
		return err
	}
	return peer.Call(ctx, bridgeipc.MethodFeishuUpdateCard, bridgeipc.IdempotencyKey("update-card", messageID, string(encoded)), params, nil)
}

func (m *RemoteMessenger) UpdateTaskListCard(ctx context.Context, messageID string, view domain.TaskListView) error {
	peer, err := m.currentPeer()
	if err != nil {
		return err
	}
	params := bridgeipc.UpdateTaskListCardParams{MessageID: messageID, View: view}
	encoded, err := json.Marshal(view)
	if err != nil {
		return err
	}
	return peer.Call(ctx, bridgeipc.MethodFeishuUpdateTaskList, bridgeipc.IdempotencyKey("update-task-list-card", messageID, string(encoded)), params, nil)
}

func (m *RemoteMessenger) UpdatePermissionsCard(ctx context.Context, messageID string, view domain.PermissionsView) error {
	peer, err := m.currentPeer()
	if err != nil {
		return err
	}
	params := bridgeipc.UpdatePermissionsCardParams{MessageID: messageID, View: view}
	encoded, err := json.Marshal(view)
	if err != nil {
		return err
	}
	return peer.Call(ctx, bridgeipc.MethodFeishuUpdatePermissions, bridgeipc.IdempotencyKey("update-permissions-card", messageID, string(encoded)), params, nil)
}

func (m *RemoteMessenger) DownloadImage(ctx context.Context, messageID, imageKey string, limit int64) ([]byte, error) {
	if limit <= 0 || limit > bridgeipc.MaxImageBytes {
		return nil, errors.New("image byte limit is invalid")
	}
	peer, err := m.currentPeer()
	if err != nil {
		return nil, err
	}
	params := bridgeipc.ImageParams{MessageID: messageID, ImageKey: imageKey, MaxBytes: limit}
	var result bridgeipc.ImageResult
	if err := peer.Call(ctx, bridgeipc.MethodFeishuImage, bridgeipc.IdempotencyKey("image", messageID, imageKey, strconv.FormatInt(limit, 10)), params, &result); err != nil {
		return nil, err
	}
	if len(result.Data) == 0 || int64(len(result.Data)) > limit {
		return nil, errors.New("gateway returned an invalid image payload")
	}
	return result.Data, nil
}

func (m *RemoteMessenger) currentPeer() (*ipc.Peer, error) {
	m.mu.RLock()
	peer := m.peer
	m.mu.RUnlock()
	if peer == nil {
		return nil, errors.New("gateway IPC connection is unavailable")
	}
	return peer, nil
}

func NotifyReady(ctx context.Context, peer *ipc.Peer, version string) error {
	version = strings.TrimSpace(version)
	if version == "" {
		return errors.New("worker version is required")
	}
	return peer.Call(ctx, bridgeipc.MethodWorkerReady, bridgeipc.IdempotencyKey("worker-ready", version), bridgeipc.ReadyInfo{
		ProtocolVersion: bridgeipc.ProtocolVersion,
		WorkerVersion:   version,
	}, nil)
}
