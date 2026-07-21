package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	lark "github.com/larksuite/oapi-sdk-go/v3"
	larknormalize "github.com/larksuite/oapi-sdk-go/v3/channel/normalize"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

var sdkCredentialPattern = regexp.MustCompile(`(?i)([?&](?:access_key|ticket|token|app_access_token|tenant_access_token)=)[^&\s]+`)

type MessageEvent struct {
	EventID      string
	SenderOpenID string
	ChatID       string
	MessageID    string
	ChatType     string
	MessageType  string
	Text         string
	ImageKey     string
	MentionedBot bool
}

type CardAction struct {
	EventID      string
	SenderOpenID string
	ChatID       string
	MessageID    string
	TaskID       string
	ApprovalID   string
	QuestionID   string
	OptionIndex  string
	Mode         domain.PermissionMode
	Action       string
}

const (
	ActionApprove     = "approve"
	ActionReject      = "reject"
	ActionCancel      = "cancel"
	ActionChoose      = "choose"
	ActionResume      = "resume"
	ActionTaskStatus  = "task_status"
	ActionTaskSwitch  = "task_switch"
	ActionTaskCancel  = "task_cancel"
	ActionPermissions = "permissions"
	apiTimeout        = 10 * time.Second
)

type CardActionResult struct {
	Toast     string
	ToastType string
}

type Handler interface {
	HandleMessage(context.Context, MessageEvent) error
	HandleCardAction(context.Context, CardAction) (CardActionResult, error)
}

type Gateway struct {
	api       *lark.Client
	ws        *larkws.Client
	handler   Handler
	logger    *slog.Logger
	redact    func(string) string
	dedup     *eventDeduper
	started   atomic.Bool
	botMu     sync.RWMutex
	botOpenID string
}

func NewGateway(appID, appSecret string, handler Handler, logger *slog.Logger) (*Gateway, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return nil, errors.New("feishu app ID is required")
	}
	if strings.TrimSpace(appSecret) == "" {
		return nil, errors.New("feishu app secret is required")
	}
	if handler == nil {
		return nil, errors.New("feishu handler is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("component", "feishu")
	redact := newRedactor(appSecret)
	sdkLog := &sdkLogger{logger: logger, redact: redact}

	api := lark.NewClient(
		appID,
		appSecret,
		lark.WithLogLevel(larkcore.LogLevelWarn),
		lark.WithLogger(sdkLog),
		lark.WithHttpClient(newImageLimitHTTPClient(http.DefaultClient)),
	)
	eventDispatcher := dispatcher.NewEventDispatcher("", "")
	ws := larkws.NewClient(
		appID,
		appSecret,
		larkws.WithEventHandler(eventDispatcher),
		larkws.WithLogLevel(larkcore.LogLevelWarn),
		larkws.WithLogger(sdkLog),
		larkws.WithOnReady(func() {
			logger.Info("feishu long connection ready")
		}),
		larkws.WithOnReconnecting(func() {
			logger.Warn("feishu long connection reconnecting")
		}),
		larkws.WithOnReconnected(func() {
			logger.Info("feishu long connection reconnected")
		}),
		larkws.WithOnDisconnected(func() {
			logger.Warn("feishu long connection disconnected")
		}),
		larkws.WithOnError(func(err error) {
			logger.Error("feishu long connection error", "error_type", fmt.Sprintf("%T", err))
		}),
	)

	gateway := &Gateway{
		api:     api,
		ws:      ws,
		handler: handler,
		logger:  logger,
		redact:  redact,
		dedup:   newEventDeduper(10_000, 15*time.Minute),
	}
	eventDispatcher.OnP2MessageReceiveV1(gateway.handleMessage)
	eventDispatcher.OnP2CardActionTrigger(gateway.handleCardAction)
	eventDispatcher.OnP2ChatAccessEventBotP2pChatEnteredV1(func(context.Context, *larkim.P2ChatAccessEventBotP2pChatEnteredV1) error {
		return nil
	})
	return gateway, nil
}

func (g *Gateway) Run(ctx context.Context) error {
	if !g.started.CompareAndSwap(false, true) {
		return errors.New("feishu gateway already started")
	}

	botOpenID, err := g.fetchBotOpenID(ctx)
	if err != nil {
		return g.wrapError("fetch feishu bot identity", err)
	}
	g.botMu.Lock()
	g.botOpenID = botOpenID
	g.botMu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		errCh <- g.ws.Start(ctx)
	}()

	select {
	case <-ctx.Done():
		g.ws.Close()
		return nil
	case err := <-errCh:
		if err != nil {
			return g.wrapError("run feishu long connection", err)
		}
		return nil
	}
}

func (g *Gateway) handleMessage(ctx context.Context, event *larkim.P2MessageReceiveV1) error {
	startedAt := time.Now()
	message, deliver, err := g.parseMessage(event)
	if err != nil {
		g.logger.Warn("ignored malformed feishu message", "error_type", fmt.Sprintf("%T", err))
		return nil
	}
	if !deliver {
		return nil
	}

	dedupKey := message.EventID
	if dedupKey == "" {
		dedupKey = "message:" + message.MessageID
		message.EventID = dedupKey
	}
	if !g.dedup.Begin(dedupKey) {
		return nil
	}
	if err := g.handler.HandleMessage(ctx, message); err != nil {
		g.dedup.Forget(dedupKey)
		g.logger.Error("feishu message handler failed", "event_id", message.EventID, "error_type", fmt.Sprintf("%T", err))
		return errors.New("feishu message handler failed")
	}
	g.logger.Info("feishu message handled",
		"event_id", message.EventID,
		"message_id", message.MessageID,
		"duration_ms", time.Since(startedAt).Milliseconds(),
	)
	return nil
}

func (g *Gateway) parseMessage(event *larkim.P2MessageReceiveV1) (MessageEvent, bool, error) {
	if event == nil || event.Event == nil || event.Event.Message == nil || event.Event.Sender == nil || event.Event.Sender.SenderId == nil {
		return MessageEvent{}, false, errors.New("missing message event fields")
	}

	msg := event.Event.Message
	messageType := value(msg.MessageType)
	if messageType != "text" && messageType != "image" && messageType != "post" {
		return MessageEvent{}, false, nil
	}

	result := MessageEvent{
		SenderOpenID: value(event.Event.Sender.SenderId.OpenId),
		ChatID:       value(msg.ChatId),
		MessageID:    value(msg.MessageId),
		ChatType:     value(msg.ChatType),
		MessageType:  messageType,
	}
	if event.EventV2Base != nil && event.EventV2Base.Header != nil {
		result.EventID = event.EventV2Base.Header.EventID
	}
	if result.SenderOpenID == "" || result.ChatID == "" || result.MessageID == "" {
		return MessageEvent{}, false, errors.New("missing message identity")
	}
	if msg.Content == nil {
		return MessageEvent{}, false, fmt.Errorf("invalid %s message content", messageType)
	}
	switch messageType {
	case "text":
		var content struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(*msg.Content), &content) != nil {
			return MessageEvent{}, false, errors.New("invalid text message content")
		}
		result.Text = content.Text
	case "image":
		var content struct {
			ImageKey string `json:"image_key"`
		}
		if json.Unmarshal([]byte(*msg.Content), &content) != nil {
			return MessageEvent{}, false, errors.New("invalid image message content")
		}
		result.ImageKey = strings.TrimSpace(content.ImageKey)
		if result.ImageKey == "" {
			return MessageEvent{}, false, errors.New("image message content has no image_key")
		}
	case "post":
		text, resources := larknormalize.ParseContent(messageType, *msg.Content)
		imageKeys := make([]string, 0, len(resources))
		for _, resource := range resources {
			if resource.Type != "image" {
				continue
			}
			imageKey := strings.TrimSpace(resource.FileKey)
			if imageKey != "" {
				imageKeys = append(imageKeys, imageKey)
			}
		}
		if len(imageKeys) == 0 {
			return MessageEvent{}, false, nil
		}
		if len(imageKeys) != 1 {
			g.logger.Warn("ignored feishu post with unsupported image count",
				"message_id", result.MessageID,
				"image_count", len(imageKeys),
			)
			return MessageEvent{}, false, nil
		}
		result.MessageType = "image"
		result.ImageKey = imageKeys[0]
		result.Text = strings.TrimSpace(strings.ReplaceAll(text, "![image]("+result.ImageKey+")", ""))
	}

	switch result.ChatType {
	case "p2p":
	case "group", "topic_group":
		if result.MessageType == "image" {
			return MessageEvent{}, false, nil
		}
		botOpenID := g.currentBotOpenID()
		if botOpenID == "" {
			return MessageEvent{}, false, errors.New("bot identity is unavailable")
		}
		for _, mention := range msg.Mentions {
			if mention == nil || mention.Id == nil || value(mention.Id.OpenId) != botOpenID {
				continue
			}
			result.MentionedBot = true
			if mention.Key != nil {
				result.Text = strings.ReplaceAll(result.Text, *mention.Key, "")
			}
		}
		if !result.MentionedBot {
			return MessageEvent{}, false, nil
		}
	default:
		return MessageEvent{}, false, errors.New("unsupported chat type")
	}
	if result.MessageType == "image" {
		return result, true, nil
	}
	result.Text = strings.TrimSpace(result.Text)
	if result.Text == "" {
		return MessageEvent{}, false, nil
	}
	return result, true, nil
}

func (g *Gateway) handleCardAction(ctx context.Context, event *callback.CardActionTriggerEvent) (*callback.CardActionTriggerResponse, error) {
	action, ok := parseCardAction(event)
	if !ok {
		return toastResponse("warning", "无效的卡片操作"), nil
	}

	dedupKey := action.EventID
	if dedupKey == "" {
		dedupKey = strings.Join([]string{"card", action.MessageID, action.SenderOpenID, action.Action, action.TaskID, action.ApprovalID, action.QuestionID, action.OptionIndex, string(action.Mode)}, ":")
		action.EventID = dedupKey
	}
	if !g.dedup.Begin(dedupKey) {
		return toastResponse("info", "操作已处理"), nil
	}

	result, err := g.handler.HandleCardAction(ctx, action)
	if err != nil {
		g.dedup.Forget(dedupKey)
		g.logger.Error("feishu card action handler failed", "event_id", action.EventID, "error_type", fmt.Sprintf("%T", err))
		return nil, errors.New("feishu card action handler failed")
	}
	if strings.TrimSpace(result.Toast) == "" {
		return nil, nil
	}
	return toastResponse(result.ToastType, result.Toast), nil
}

func parseCardAction(event *callback.CardActionTriggerEvent) (CardAction, bool) {
	if event == nil || event.Event == nil || event.Event.Operator == nil || event.Event.Context == nil || event.Event.Action == nil {
		return CardAction{}, false
	}
	valueMap := event.Event.Action.Value
	result := CardAction{
		SenderOpenID: event.Event.Operator.OpenID,
		ChatID:       event.Event.Context.OpenChatID,
		MessageID:    event.Event.Context.OpenMessageID,
		TaskID:       mapString(valueMap, "taskId"),
		ApprovalID:   mapString(valueMap, "approvalId"),
		QuestionID:   mapString(valueMap, "questionId"),
		OptionIndex:  mapString(valueMap, "optionIndex"),
		Mode:         domain.PermissionMode(mapString(valueMap, "mode")),
		Action:       mapString(valueMap, "action"),
	}
	if event.EventV2Base != nil && event.EventV2Base.Header != nil {
		result.EventID = event.EventV2Base.Header.EventID
	}
	if result.SenderOpenID == "" || result.ChatID == "" || result.MessageID == "" || result.TaskID == "" {
		return CardAction{}, false
	}
	switch result.Action {
	case ActionApprove, ActionReject:
		if result.ApprovalID == "" {
			return CardAction{}, false
		}
	case ActionChoose:
		if result.ApprovalID == "" || result.QuestionID == "" || result.OptionIndex == "" {
			return CardAction{}, false
		}
	case ActionPermissions:
		if _, ok := permissionModeLabel(result.Mode); !ok {
			return CardAction{}, false
		}
	case ActionCancel, ActionResume, ActionTaskStatus, ActionTaskSwitch, ActionTaskCancel:
	default:
		return CardAction{}, false
	}
	return result, true
}

func (g *Gateway) fetchBotOpenID(ctx context.Context) (string, error) {
	requestCtx, cancel := withAPITimeout(ctx)
	defer cancel()
	resp, err := g.api.Get(requestCtx, "/open-apis/bot/v3/info", nil, larkcore.AccessTokenTypeTenant)
	if err != nil {
		return "", err
	}
	if resp == nil {
		return "", errors.New("empty bot identity response")
	}
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("bot identity HTTP status %d", resp.StatusCode)
	}
	var payload struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Bot  struct {
			OpenID string `json:"open_id"`
		} `json:"bot"`
	}
	if err := json.Unmarshal(resp.RawBody, &payload); err != nil {
		return "", fmt.Errorf("decode bot identity response: %w", err)
	}
	if payload.Code != 0 {
		return "", fmt.Errorf("bot identity API code %d: %s", payload.Code, g.redact(payload.Msg))
	}
	if payload.Bot.OpenID == "" {
		return "", errors.New("bot identity response has no open_id")
	}
	return payload.Bot.OpenID, nil
}

func withAPITimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, apiTimeout)
}

func (g *Gateway) currentBotOpenID() string {
	g.botMu.RLock()
	defer g.botMu.RUnlock()
	return g.botOpenID
}

func (g *Gateway) wrapError(operation string, err error) error {
	return fmt.Errorf("%s: %s", operation, g.redact(err.Error()))
}

func toastResponse(toastType, content string) *callback.CardActionTriggerResponse {
	switch toastType {
	case "success", "warning", "error", "info":
	default:
		toastType = "info"
	}
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: toastType, Content: content},
	}
}

func mapString(values map[string]interface{}, key string) string {
	if values == nil {
		return ""
	}
	value, _ := values[key].(string)
	return strings.TrimSpace(value)
}

func value(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

type eventDeduper struct {
	mu      sync.Mutex
	entries map[string]time.Time
	max     int
	ttl     time.Duration
}

func newEventDeduper(max int, ttl time.Duration) *eventDeduper {
	return &eventDeduper{entries: make(map[string]time.Time), max: max, ttl: ttl}
}

func (d *eventDeduper) Begin(key string) bool {
	if key == "" {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	now := time.Now()
	if expiresAt, exists := d.entries[key]; exists && expiresAt.After(now) {
		return false
	}
	if len(d.entries) >= d.max {
		var oldestKey string
		var oldestExpiry time.Time
		for entryKey, expiresAt := range d.entries {
			if !expiresAt.After(now) {
				delete(d.entries, entryKey)
				continue
			}
			if oldestKey == "" || expiresAt.Before(oldestExpiry) {
				oldestKey, oldestExpiry = entryKey, expiresAt
			}
		}
		if len(d.entries) >= d.max && oldestKey != "" {
			delete(d.entries, oldestKey)
		}
	}
	d.entries[key] = now.Add(d.ttl)
	return true
}

func (d *eventDeduper) Forget(key string) {
	d.mu.Lock()
	delete(d.entries, key)
	d.mu.Unlock()
}

type sdkLogger struct {
	logger *slog.Logger
	redact func(string) string
}

func (l *sdkLogger) Debug(ctx context.Context, args ...interface{}) {
	l.log(ctx, slog.LevelDebug, args...)
}

func (l *sdkLogger) Info(ctx context.Context, args ...interface{}) {
	l.log(ctx, slog.LevelInfo, args...)
}

func (l *sdkLogger) Warn(ctx context.Context, args ...interface{}) {
	l.log(ctx, slog.LevelWarn, args...)
}

func (l *sdkLogger) Error(ctx context.Context, args ...interface{}) {
	l.log(ctx, slog.LevelError, args...)
}

func (l *sdkLogger) log(ctx context.Context, level slog.Level, args ...interface{}) {
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		parts = append(parts, l.redact(fmt.Sprint(arg)))
	}
	l.logger.Log(ctx, level, "feishu sdk", "detail", strings.Join(parts, " "))
}

func newRedactor(secret string) func(string) string {
	return func(value string) string {
		value = sdkCredentialPattern.ReplaceAllString(value, `${1}[REDACTED]`)
		if secret != "" {
			value = strings.ReplaceAll(value, secret, "[REDACTED]")
		}
		return value
	}
}
