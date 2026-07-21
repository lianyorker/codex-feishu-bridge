package feishu

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

const maxMessageImageBytes = int64(10 << 20)

var ErrImageDownloadTooLarge = errors.New("feishu image response exceeds 10 MiB limit")

type imageLimitHTTPClient struct {
	next     larkcore.HttpClient
	maxBytes int64
}

func newImageLimitHTTPClient(next larkcore.HttpClient) larkcore.HttpClient {
	if next == nil {
		next = http.DefaultClient
	}
	return &imageLimitHTTPClient{next: next, maxBytes: maxMessageImageBytes}
}

func (c *imageLimitHTTPClient) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.next.Do(req)
	if err != nil || resp == nil || resp.Body == nil || !isMessageImageResourceRequest(req) {
		return resp, err
	}
	resp.Body = &imageLimitReadCloser{
		body:      resp.Body,
		remaining: c.maxBytes + 1,
	}
	return resp, nil
}

func isMessageImageResourceRequest(req *http.Request) bool {
	if req == nil || req.URL == nil || req.Method != http.MethodGet || req.URL.Query().Get("type") != "image" {
		return false
	}
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	return len(parts) == 7 &&
		parts[0] == "open-apis" &&
		parts[1] == "im" &&
		parts[2] == "v1" &&
		parts[3] == "messages" &&
		parts[4] != "" &&
		parts[5] == "resources" &&
		parts[6] != ""
}

type imageLimitReadCloser struct {
	body      io.ReadCloser
	remaining int64
	closeOnce sync.Once
	closeErr  error
}

func (r *imageLimitReadCloser) Read(buffer []byte) (int, error) {
	if r.remaining <= 0 {
		_ = r.Close()
		return 0, ErrImageDownloadTooLarge
	}
	if int64(len(buffer)) > r.remaining {
		buffer = buffer[:int(r.remaining)]
	}
	read, err := r.body.Read(buffer)
	r.remaining -= int64(read)
	if r.remaining == 0 {
		_ = r.Close()
		return read, ErrImageDownloadTooLarge
	}
	return read, err
}

func (r *imageLimitReadCloser) Close() error {
	r.closeOnce.Do(func() {
		r.closeErr = r.body.Close()
	})
	return r.closeErr
}

func (g *Gateway) DownloadImage(ctx context.Context, messageID, imageKey string, maxBytes int64) ([]byte, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return nil, errors.New("download image message ID is required")
	}
	imageKey = strings.TrimSpace(imageKey)
	if imageKey == "" {
		return nil, errors.New("download image key is required")
	}
	if maxBytes <= 0 || maxBytes > maxMessageImageBytes {
		return nil, errors.New("download image byte limit is invalid")
	}
	if g == nil || g.api == nil {
		return nil, errors.New("download feishu image: API client is unavailable")
	}

	req := larkim.NewGetMessageResourceReqBuilder().
		MessageId(messageID).
		FileKey(imageKey).
		Type("image").
		Build()
	requestCtx, cancel := withAPITimeout(ctx)
	defer cancel()
	resp, err := g.api.Im.V1.MessageResource.Get(requestCtx, req)
	if err != nil {
		if errors.Is(err, ErrImageDownloadTooLarge) {
			return nil, fmt.Errorf("download feishu image: %w", err)
		}
		return nil, g.wrapError("download feishu image", err)
	}
	if resp == nil || resp.ApiResp == nil {
		return nil, errors.New("download feishu image: empty response")
	}
	if !resp.Success() {
		return nil, g.apiError("download feishu image", resp.Code, resp.Msg, resp.RequestId())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download feishu image: HTTP status %d", resp.StatusCode)
	}
	content := resp.RawBody
	if int64(len(content)) > maxBytes {
		return nil, fmt.Errorf("download feishu image: image exceeds %d bytes", maxBytes)
	}
	if len(content) == 0 {
		return nil, errors.New("download feishu image: empty image response")
	}
	return content, nil
}

func (g *Gateway) ReplyText(ctx context.Context, messageID, text string) error {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return errors.New("reply message ID is required")
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("reply text is required")
	}
	content, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return fmt.Errorf("encode reply text: %w", err)
	}
	req := larkim.NewReplyMessageReqBuilder().
		MessageId(messageID).
		Body(larkim.NewReplyMessageReqBodyBuilder().
			MsgType("text").
			Content(string(content)).
			Uuid(replyIdempotencyUUID(messageID)).
			Build()).
		Build()
	requestCtx, cancel := withAPITimeout(ctx)
	defer cancel()
	resp, err := g.api.Im.V1.Message.Reply(requestCtx, req)
	if err != nil {
		return g.wrapError("reply feishu message", err)
	}
	if resp == nil {
		return errors.New("reply feishu message: empty response")
	}
	if !resp.Success() {
		return g.apiError("reply feishu message", resp.Code, resp.Msg, resp.RequestId())
	}
	return nil
}

func (g *Gateway) SendText(ctx context.Context, chatID, notificationID, text string) error {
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
	content, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return fmt.Errorf("encode text message: %w", err)
	}
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType("chat_id").
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(chatID).
			MsgType("text").
			Content(string(content)).
			Uuid(textMessageIdempotencyUUID(notificationID)).
			Build()).
		Build()
	requestCtx, cancel := withAPITimeout(ctx)
	defer cancel()
	resp, err := g.api.Im.V1.Message.Create(requestCtx, req)
	if err != nil {
		return g.wrapError("send feishu text message", err)
	}
	if resp == nil {
		return errors.New("send feishu text message: empty response")
	}
	if !resp.Success() {
		return g.apiError("send feishu text message", resp.Code, resp.Msg, resp.RequestId())
	}
	return nil
}

func (g *Gateway) SendTaskCard(ctx context.Context, chatID string, view domain.TaskView) (string, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return "", errors.New("task card chat ID is required")
	}
	content, err := buildTaskCard(view)
	if err != nil {
		return "", err
	}
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType("chat_id").
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(chatID).
			MsgType("interactive").
			Content(content).
			Uuid(taskCardIdempotencyUUID(view.Task.ID)).
			Build()).
		Build()
	requestCtx, cancel := withAPITimeout(ctx)
	defer cancel()
	resp, err := g.api.Im.V1.Message.Create(requestCtx, req)
	if err != nil {
		return "", g.wrapError("send feishu task card", err)
	}
	if resp == nil {
		return "", errors.New("send feishu task card: empty response")
	}
	if !resp.Success() {
		return "", g.apiError("send feishu task card", resp.Code, resp.Msg, resp.RequestId())
	}
	if resp.Data == nil || resp.Data.MessageId == nil || *resp.Data.MessageId == "" {
		return "", errors.New("send feishu task card: response has no message_id")
	}
	return *resp.Data.MessageId, nil
}

func (g *Gateway) SendResumeCard(ctx context.Context, chatID string, view domain.ResumeView) (string, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return "", errors.New("resume card chat ID is required")
	}
	content, err := buildResumeCard(view)
	if err != nil {
		return "", err
	}
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType("chat_id").
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(chatID).
			MsgType("interactive").
			Content(content).
			Uuid(resumeCardIdempotencyUUID(view.ID)).
			Build()).
		Build()
	requestCtx, cancel := withAPITimeout(ctx)
	defer cancel()
	resp, err := g.api.Im.V1.Message.Create(requestCtx, req)
	if err != nil {
		return "", g.wrapError("send feishu resume card", err)
	}
	if resp == nil {
		return "", errors.New("send feishu resume card: empty response")
	}
	if !resp.Success() {
		return "", g.apiError("send feishu resume card", resp.Code, resp.Msg, resp.RequestId())
	}
	if resp.Data == nil || resp.Data.MessageId == nil || *resp.Data.MessageId == "" {
		return "", errors.New("send feishu resume card: response has no message_id")
	}
	return *resp.Data.MessageId, nil
}

func (g *Gateway) SendTaskListCard(ctx context.Context, chatID string, view domain.TaskListView) (string, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return "", errors.New("task list card chat ID is required")
	}
	content, err := buildTaskListCard(view)
	if err != nil {
		return "", err
	}
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType("chat_id").
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(chatID).
			MsgType("interactive").
			Content(content).
			Uuid(taskListCardIdempotencyUUID(view.ID)).
			Build()).
		Build()
	requestCtx, cancel := withAPITimeout(ctx)
	defer cancel()
	resp, err := g.api.Im.V1.Message.Create(requestCtx, req)
	if err != nil {
		return "", g.wrapError("send feishu task list card", err)
	}
	if resp == nil {
		return "", errors.New("send feishu task list card: empty response")
	}
	if !resp.Success() {
		return "", g.apiError("send feishu task list card", resp.Code, resp.Msg, resp.RequestId())
	}
	if resp.Data == nil || resp.Data.MessageId == nil || *resp.Data.MessageId == "" {
		return "", errors.New("send feishu task list card: response has no message_id")
	}
	return *resp.Data.MessageId, nil
}

func (g *Gateway) SendPermissionsCard(ctx context.Context, chatID string, view domain.PermissionsView) (string, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return "", errors.New("permissions card chat ID is required")
	}
	content, err := buildPermissionsCard(view)
	if err != nil {
		return "", err
	}
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType("chat_id").
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(chatID).
			MsgType("interactive").
			Content(content).
			Uuid(permissionsCardIdempotencyUUID(view.ID)).
			Build()).
		Build()
	requestCtx, cancel := withAPITimeout(ctx)
	defer cancel()
	resp, err := g.api.Im.V1.Message.Create(requestCtx, req)
	if err != nil {
		return "", g.wrapError("send feishu permissions card", err)
	}
	if resp == nil {
		return "", errors.New("send feishu permissions card: empty response")
	}
	if !resp.Success() {
		return "", g.apiError("send feishu permissions card", resp.Code, resp.Msg, resp.RequestId())
	}
	if resp.Data == nil || resp.Data.MessageId == nil || *resp.Data.MessageId == "" {
		return "", errors.New("send feishu permissions card: response has no message_id")
	}
	return *resp.Data.MessageId, nil
}

func (g *Gateway) UpdateTaskCard(ctx context.Context, messageID string, view domain.TaskView) error {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return errors.New("task card message ID is required")
	}
	content, err := buildTaskCard(view)
	if err != nil {
		return err
	}
	req := larkim.NewPatchMessageReqBuilder().
		MessageId(messageID).
		Body(larkim.NewPatchMessageReqBodyBuilder().Content(content).Build()).
		Build()
	requestCtx, cancel := withAPITimeout(ctx)
	defer cancel()
	resp, err := g.api.Im.V1.Message.Patch(requestCtx, req)
	if err != nil {
		return g.wrapError("update feishu task card", err)
	}
	if resp == nil {
		return errors.New("update feishu task card: empty response")
	}
	if !resp.Success() {
		return g.apiError("update feishu task card", resp.Code, resp.Msg, resp.RequestId())
	}
	return nil
}

func (g *Gateway) UpdateTaskListCard(ctx context.Context, messageID string, view domain.TaskListView) error {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return errors.New("task list card message ID is required")
	}
	content, err := buildTaskListCard(view)
	if err != nil {
		return err
	}
	req := larkim.NewPatchMessageReqBuilder().
		MessageId(messageID).
		Body(larkim.NewPatchMessageReqBodyBuilder().Content(content).Build()).
		Build()
	requestCtx, cancel := withAPITimeout(ctx)
	defer cancel()
	resp, err := g.api.Im.V1.Message.Patch(requestCtx, req)
	if err != nil {
		return g.wrapError("update feishu task list card", err)
	}
	if resp == nil {
		return errors.New("update feishu task list card: empty response")
	}
	if !resp.Success() {
		return g.apiError("update feishu task list card", resp.Code, resp.Msg, resp.RequestId())
	}
	return nil
}

func (g *Gateway) UpdatePermissionsCard(ctx context.Context, messageID string, view domain.PermissionsView) error {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return errors.New("permissions card message ID is required")
	}
	content, err := buildPermissionsCard(view)
	if err != nil {
		return err
	}
	req := larkim.NewPatchMessageReqBuilder().
		MessageId(messageID).
		Body(larkim.NewPatchMessageReqBodyBuilder().Content(content).Build()).
		Build()
	requestCtx, cancel := withAPITimeout(ctx)
	defer cancel()
	resp, err := g.api.Im.V1.Message.Patch(requestCtx, req)
	if err != nil {
		return g.wrapError("update feishu permissions card", err)
	}
	if resp == nil {
		return errors.New("update feishu permissions card: empty response")
	}
	if !resp.Success() {
		return g.apiError("update feishu permissions card", resp.Code, resp.Msg, resp.RequestId())
	}
	return nil
}

func (g *Gateway) apiError(operation string, code int, message, requestID string) error {
	return fmt.Errorf("%s: code=%d message=%s request_id=%s", operation, code, g.redact(message), requestID)
}

func replyIdempotencyUUID(messageID string) string {
	return idempotencyUUID("reply", messageID)
}

func textMessageIdempotencyUUID(notificationID string) string {
	return idempotencyUUID("text-message", notificationID)
}

func taskCardIdempotencyUUID(taskID string) string {
	return idempotencyUUID("task-card", taskID)
}

func resumeCardIdempotencyUUID(resumeID string) string {
	return idempotencyUUID("resume-card", resumeID)
}

func taskListCardIdempotencyUUID(listID string) string {
	return idempotencyUUID("task-list-card", listID)
}

func permissionsCardIdempotencyUUID(viewID string) string {
	return idempotencyUUID("permissions-card", viewID)
}

func idempotencyUUID(scope, identity string) string {
	// UUIDv5 keeps Feishu retries idempotent across process restarts without
	// exposing the source identifier in the UUID itself.
	namespace := [16]byte{0xe4, 0x6c, 0x7a, 0x7b, 0x0a, 0x4e, 0x5a, 0x2d, 0x9f, 0x8d, 0x4a, 0x52, 0x31, 0x64, 0x88, 0x73}
	hash := sha1.New()
	_, _ = hash.Write(namespace[:])
	_, _ = hash.Write([]byte(scope))
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write([]byte(identity))
	sum := hash.Sum(nil)
	var bytes [16]byte
	copy(bytes[:], sum)
	bytes[6] = (bytes[6] & 0x0f) | 0x50
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	encoded := make([]byte, 36)
	hex.Encode(encoded[0:8], bytes[0:4])
	encoded[8] = '-'
	hex.Encode(encoded[9:13], bytes[4:6])
	encoded[13] = '-'
	hex.Encode(encoded[14:18], bytes[6:8])
	encoded[18] = '-'
	hex.Encode(encoded[19:23], bytes[8:10])
	encoded[23] = '-'
	hex.Encode(encoded[24:36], bytes[10:16])
	return string(encoded)
}
