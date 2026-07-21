package bridgeipc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

const ProtocolVersion = 6

const (
	MethodWorkerReady             = "worker.ready"
	MethodBridgeMessage           = "bridge.message"
	MethodBridgeCardAction        = "bridge.cardAction"
	MethodFeishuReplyText         = "feishu.replyText"
	MethodFeishuSendText          = "feishu.sendText"
	MethodFeishuSendCard          = "feishu.sendTaskCard"
	MethodFeishuResumeCard        = "feishu.sendResumeCard"
	MethodFeishuTaskList          = "feishu.sendTaskListCard"
	MethodFeishuPermissions       = "feishu.sendPermissionsCard"
	MethodFeishuUpdateCard        = "feishu.updateTaskCard"
	MethodFeishuUpdateTaskList    = "feishu.updateTaskListCard"
	MethodFeishuUpdatePermissions = "feishu.updatePermissionsCard"
	MethodFeishuImage             = "feishu.downloadImage"
)

const MaxImageBytes = int64(10 << 20)

type ReadyInfo struct {
	ProtocolVersion int    `json:"protocolVersion"`
	WorkerVersion   string `json:"workerVersion"`
}

type MessageParams struct {
	EventID      string `json:"eventId"`
	MessageID    string `json:"messageId"`
	ChatID       string `json:"chatId"`
	SenderOpenID string `json:"senderOpenId"`
	ChatType     string `json:"chatType"`
	MessageType  string `json:"messageType"`
	Text         string `json:"text"`
	ImageKey     string `json:"imageKey"`
	Mentioned    bool   `json:"mentioned"`
}

type CardActionParams struct {
	EventID        string                `json:"eventId"`
	ChatID         string                `json:"chatId"`
	MessageID      string                `json:"messageId"`
	OperatorOpenID string                `json:"operatorOpenId"`
	TaskID         string                `json:"taskId"`
	ApprovalID     string                `json:"approvalId"`
	QuestionID     string                `json:"questionId"`
	OptionIndex    string                `json:"optionIndex"`
	Mode           domain.PermissionMode `json:"mode"`
	Action         string                `json:"action"`
}

type ActionResult struct {
	Message   string `json:"message"`
	ToastType string `json:"toastType,omitempty"`
}

type ReplyTextParams struct {
	MessageID string `json:"messageId"`
	Text      string `json:"text"`
}

type SendTextParams struct {
	ChatID         string `json:"chatId"`
	NotificationID string `json:"notificationId"`
	Text           string `json:"text"`
}

type SendCardParams struct {
	ChatID string          `json:"chatId"`
	View   domain.TaskView `json:"view"`
}

type SendCardResult struct {
	MessageID string `json:"messageId"`
}

type SendResumeCardParams struct {
	ChatID string            `json:"chatId"`
	View   domain.ResumeView `json:"view"`
}

type SendTaskListCardParams struct {
	ChatID string              `json:"chatId"`
	View   domain.TaskListView `json:"view"`
}

type SendPermissionsCardParams struct {
	ChatID string                 `json:"chatId"`
	View   domain.PermissionsView `json:"view"`
}

type UpdateCardParams struct {
	MessageID string          `json:"messageId"`
	View      domain.TaskView `json:"view"`
}

type UpdateTaskListCardParams struct {
	MessageID string              `json:"messageId"`
	View      domain.TaskListView `json:"view"`
}

type UpdatePermissionsCardParams struct {
	MessageID string                 `json:"messageId"`
	View      domain.PermissionsView `json:"view"`
}

type ImageParams struct {
	MessageID string `json:"messageId"`
	ImageKey  string `json:"imageKey"`
	MaxBytes  int64  `json:"maxBytes"`
}

type ImageResult struct {
	Data []byte `json:"data"`
}

func DecodeParams(raw json.RawMessage, target any) error {
	if len(raw) == 0 {
		return errors.New("IPC parameters are required")
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return fmt.Errorf("decode IPC parameters: %w", err)
	}
	return nil
}

func IdempotencyKey(scope string, values ...string) string {
	hash := sha256.New()
	hash.Write([]byte(scope))
	for _, value := range values {
		hash.Write([]byte{0})
		hash.Write([]byte(value))
	}
	return scope + ":" + hex.EncodeToString(hash.Sum(nil))
}
