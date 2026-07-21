package gateway

import (
	"context"
	"errors"
	"strings"

	"github.com/lianyorker/codex-feishu-bridge/internal/bridgeipc"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	"github.com/lianyorker/codex-feishu-bridge/internal/feishu"
	"github.com/lianyorker/codex-feishu-bridge/internal/ipc"
)

type Messenger interface {
	ReplyText(context.Context, string, string) error
	SendText(context.Context, string, string, string) error
	SendTaskCard(context.Context, string, domain.TaskView) (string, error)
	SendResumeCard(context.Context, string, domain.ResumeView) (string, error)
	SendTaskListCard(context.Context, string, domain.TaskListView) (string, error)
	SendPermissionsCard(context.Context, string, domain.PermissionsView) (string, error)
	UpdateTaskCard(context.Context, string, domain.TaskView) error
	UpdateTaskListCard(context.Context, string, domain.TaskListView) error
	UpdatePermissionsCard(context.Context, string, domain.PermissionsView) error
	DownloadImage(context.Context, string, string, int64) ([]byte, error)
}

type RemoteHandler struct {
	peer *ipc.Peer
}

func NewRemoteHandler(peer *ipc.Peer) (*RemoteHandler, error) {
	if peer == nil {
		return nil, errors.New("gateway IPC peer is required")
	}
	return &RemoteHandler{peer: peer}, nil
}

func (h *RemoteHandler) HandleMessage(ctx context.Context, event feishu.MessageEvent) error {
	params := bridgeipc.MessageParams{
		EventID: event.EventID, MessageID: event.MessageID, ChatID: event.ChatID,
		SenderOpenID: event.SenderOpenID, ChatType: event.ChatType, MessageType: event.MessageType,
		Text: event.Text, ImageKey: event.ImageKey, Mentioned: event.MentionedBot,
	}
	return h.peer.Call(ctx, bridgeipc.MethodBridgeMessage, bridgeipc.IdempotencyKey("message", event.EventID), params, nil)
}

func (h *RemoteHandler) HandleCardAction(ctx context.Context, action feishu.CardAction) (feishu.CardActionResult, error) {
	params := bridgeipc.CardActionParams{
		EventID: action.EventID, ChatID: action.ChatID, MessageID: action.MessageID,
		OperatorOpenID: action.SenderOpenID, TaskID: action.TaskID, ApprovalID: action.ApprovalID,
		QuestionID: action.QuestionID, OptionIndex: action.OptionIndex, Action: action.Action,
		Mode: action.Mode,
	}
	var result bridgeipc.ActionResult
	if err := h.peer.Call(ctx, bridgeipc.MethodBridgeCardAction, bridgeipc.IdempotencyKey("card-action", action.EventID), params, &result); err != nil {
		return feishu.CardActionResult{}, err
	}
	toastType := strings.TrimSpace(result.ToastType)
	switch toastType {
	case "success", "warning", "error", "info":
	default:
		toastType = "info"
	}
	return feishu.CardActionResult{Toast: result.Message, ToastType: toastType}, nil
}

func RegisterHandlers(peer *ipc.Peer, messenger Messenger) error {
	if peer == nil || messenger == nil {
		return errors.New("gateway peer and messenger are required")
	}
	if err := peer.Handle(bridgeipc.MethodFeishuReplyText, func(ctx context.Context, request ipc.Request) (any, error) {
		var params bridgeipc.ReplyTextParams
		if err := bridgeipc.DecodeParams(request.Params, &params); err != nil {
			return nil, err
		}
		return struct{}{}, messenger.ReplyText(ctx, params.MessageID, params.Text)
	}); err != nil {
		return err
	}
	if err := peer.Handle(bridgeipc.MethodFeishuSendText, func(ctx context.Context, request ipc.Request) (any, error) {
		var params bridgeipc.SendTextParams
		if err := bridgeipc.DecodeParams(request.Params, &params); err != nil {
			return nil, err
		}
		return struct{}{}, messenger.SendText(ctx, params.ChatID, params.NotificationID, params.Text)
	}); err != nil {
		return err
	}
	if err := peer.Handle(bridgeipc.MethodFeishuSendCard, func(ctx context.Context, request ipc.Request) (any, error) {
		var params bridgeipc.SendCardParams
		if err := bridgeipc.DecodeParams(request.Params, &params); err != nil {
			return nil, err
		}
		messageID, err := messenger.SendTaskCard(ctx, params.ChatID, params.View)
		return bridgeipc.SendCardResult{MessageID: messageID}, err
	}); err != nil {
		return err
	}
	if err := peer.Handle(bridgeipc.MethodFeishuResumeCard, func(ctx context.Context, request ipc.Request) (any, error) {
		var params bridgeipc.SendResumeCardParams
		if err := bridgeipc.DecodeParams(request.Params, &params); err != nil {
			return nil, err
		}
		messageID, err := messenger.SendResumeCard(ctx, params.ChatID, params.View)
		return bridgeipc.SendCardResult{MessageID: messageID}, err
	}); err != nil {
		return err
	}
	if err := peer.Handle(bridgeipc.MethodFeishuTaskList, func(ctx context.Context, request ipc.Request) (any, error) {
		var params bridgeipc.SendTaskListCardParams
		if err := bridgeipc.DecodeParams(request.Params, &params); err != nil {
			return nil, err
		}
		messageID, err := messenger.SendTaskListCard(ctx, params.ChatID, params.View)
		return bridgeipc.SendCardResult{MessageID: messageID}, err
	}); err != nil {
		return err
	}
	if err := peer.Handle(bridgeipc.MethodFeishuPermissions, func(ctx context.Context, request ipc.Request) (any, error) {
		var params bridgeipc.SendPermissionsCardParams
		if err := bridgeipc.DecodeParams(request.Params, &params); err != nil {
			return nil, err
		}
		messageID, err := messenger.SendPermissionsCard(ctx, params.ChatID, params.View)
		return bridgeipc.SendCardResult{MessageID: messageID}, err
	}); err != nil {
		return err
	}
	if err := peer.Handle(bridgeipc.MethodFeishuUpdateCard, func(ctx context.Context, request ipc.Request) (any, error) {
		var params bridgeipc.UpdateCardParams
		if err := bridgeipc.DecodeParams(request.Params, &params); err != nil {
			return nil, err
		}
		return struct{}{}, messenger.UpdateTaskCard(ctx, params.MessageID, params.View)
	}); err != nil {
		return err
	}
	if err := peer.Handle(bridgeipc.MethodFeishuUpdateTaskList, func(ctx context.Context, request ipc.Request) (any, error) {
		var params bridgeipc.UpdateTaskListCardParams
		if err := bridgeipc.DecodeParams(request.Params, &params); err != nil {
			return nil, err
		}
		return struct{}{}, messenger.UpdateTaskListCard(ctx, params.MessageID, params.View)
	}); err != nil {
		return err
	}
	if err := peer.Handle(bridgeipc.MethodFeishuUpdatePermissions, func(ctx context.Context, request ipc.Request) (any, error) {
		var params bridgeipc.UpdatePermissionsCardParams
		if err := bridgeipc.DecodeParams(request.Params, &params); err != nil {
			return nil, err
		}
		return struct{}{}, messenger.UpdatePermissionsCard(ctx, params.MessageID, params.View)
	}); err != nil {
		return err
	}
	return peer.Handle(bridgeipc.MethodFeishuImage, func(ctx context.Context, request ipc.Request) (any, error) {
		var params bridgeipc.ImageParams
		if err := bridgeipc.DecodeParams(request.Params, &params); err != nil {
			return nil, err
		}
		if params.MaxBytes <= 0 || params.MaxBytes > bridgeipc.MaxImageBytes {
			return nil, errors.New("image byte limit is invalid")
		}
		data, err := messenger.DownloadImage(ctx, params.MessageID, params.ImageKey, params.MaxBytes)
		if err != nil {
			return nil, err
		}
		if len(data) == 0 || int64(len(data)) > params.MaxBytes {
			return nil, errors.New("image payload is invalid")
		}
		return bridgeipc.ImageResult{Data: data}, nil
	})
}

func RegisterReadyHandler(peer *ipc.Peer) (<-chan bridgeipc.ReadyInfo, error) {
	ready := make(chan bridgeipc.ReadyInfo, 1)
	err := peer.Handle(bridgeipc.MethodWorkerReady, func(_ context.Context, request ipc.Request) (any, error) {
		var info bridgeipc.ReadyInfo
		if err := bridgeipc.DecodeParams(request.Params, &info); err != nil {
			return nil, err
		}
		if info.ProtocolVersion != bridgeipc.ProtocolVersion || strings.TrimSpace(info.WorkerVersion) == "" {
			return nil, errors.New("worker ready protocol is incompatible")
		}
		select {
		case ready <- info:
		default:
		}
		return struct{}{}, nil
	})
	return ready, err
}
