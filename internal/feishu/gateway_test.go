package feishu

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

type handlerStub struct {
	messages      []MessageEvent
	actions       []CardAction
	messageErr    error
	cardActionErr error
	cardResult    CardActionResult
}

func (h *handlerStub) HandleMessage(_ context.Context, event MessageEvent) error {
	h.messages = append(h.messages, event)
	return h.messageErr
}

func (h *handlerStub) HandleCardAction(_ context.Context, action CardAction) (CardActionResult, error) {
	h.actions = append(h.actions, action)
	return h.cardResult, h.cardActionErr
}

func TestHandleMessageParsesMentionedGroupTextAndDeduplicates(t *testing.T) {
	handler := &handlerStub{}
	gateway := newTestGateway(t, handler)
	gateway.botOpenID = "ou_bot"
	event := messageReceiveEvent("evt_1", "group", "@_user_1  run tests ", true)

	if err := gateway.handleMessage(context.Background(), event); err != nil {
		t.Fatalf("handleMessage() error = %v", err)
	}
	if err := gateway.handleMessage(context.Background(), event); err != nil {
		t.Fatalf("duplicate handleMessage() error = %v", err)
	}
	if len(handler.messages) != 1 {
		t.Fatalf("handler calls = %d, want 1", len(handler.messages))
	}
	got := handler.messages[0]
	if got.EventID != "evt_1" || got.SenderOpenID != "ou_user" || got.ChatID != "oc_chat" || got.MessageID != "om_message" {
		t.Fatalf("unexpected event identity: %+v", got)
	}
	if got.MessageType != "text" || got.Text != "run tests" || got.ImageKey != "" || !got.MentionedBot {
		t.Fatalf("unexpected parsed message: %+v", got)
	}
}

func TestHandleMessageParsesP2PImage(t *testing.T) {
	handler := &handlerStub{}
	gateway := newTestGateway(t, handler)

	if err := gateway.handleMessage(context.Background(), imageReceiveEvent("evt_image", "p2p", "img_test")); err != nil {
		t.Fatalf("handleMessage() error = %v", err)
	}
	if len(handler.messages) != 1 {
		t.Fatalf("handler calls = %d, want 1", len(handler.messages))
	}
	got := handler.messages[0]
	if got.MessageType != "image" || got.ImageKey != "img_test" || got.Text != "" || got.MentionedBot {
		t.Fatalf("unexpected parsed image message: %+v", got)
	}
}

func TestHandleMessageParsesP2PPostWithTextAndSingleImage(t *testing.T) {
	handler := &handlerStub{}
	gateway := newTestGateway(t, handler)
	event := postReceiveEvent("evt_post", "p2p", `{"zh_cn":{"content":[[{"tag":"text","text":"这个图片里面有啥"}],[{"tag":"img","image_key":"img_post"}]]}}`)

	if err := gateway.handleMessage(context.Background(), event); err != nil {
		t.Fatalf("handleMessage() error = %v", err)
	}
	if len(handler.messages) != 1 {
		t.Fatalf("handler calls = %d, want 1", len(handler.messages))
	}
	got := handler.messages[0]
	if got.MessageType != "image" || got.Text != "这个图片里面有啥" || got.ImageKey != "img_post" || got.MentionedBot {
		t.Fatalf("unexpected parsed post message: %+v", got)
	}
}

func TestHandleMessageParsesP2PPostWithSingleImageOnly(t *testing.T) {
	handler := &handlerStub{}
	gateway := newTestGateway(t, handler)
	event := postReceiveEvent("evt_post_image", "p2p", `{"zh_cn":{"content":[[{"tag":"img","image_key":"img_post_only"}]]}}`)

	if err := gateway.handleMessage(context.Background(), event); err != nil {
		t.Fatalf("handleMessage() error = %v", err)
	}
	if len(handler.messages) != 1 {
		t.Fatalf("handler calls = %d, want 1", len(handler.messages))
	}
	got := handler.messages[0]
	if got.MessageType != "image" || got.Text != "" || got.ImageKey != "img_post_only" {
		t.Fatalf("unexpected parsed image-only post: %+v", got)
	}
}

func TestHandleMessageParsesP2PPostContentV2(t *testing.T) {
	handler := &handlerStub{}
	gateway := newTestGateway(t, handler)
	event := postReceiveEvent("evt_post_v2", "p2p", `{"zh_cn":{"content_v2":[[{"tag":"md","text":"请分析报错\n![image](img_post_v2)"}]]}}`)

	if err := gateway.handleMessage(context.Background(), event); err != nil {
		t.Fatalf("handleMessage() error = %v", err)
	}
	if len(handler.messages) != 1 {
		t.Fatalf("handler calls = %d, want 1", len(handler.messages))
	}
	got := handler.messages[0]
	if got.MessageType != "image" || got.Text != "请分析报错" || got.ImageKey != "img_post_v2" {
		t.Fatalf("unexpected parsed content_v2 post: %+v", got)
	}
}

func TestHandleMessageIgnoresP2PPostWithMultipleImagesAndLogs(t *testing.T) {
	handler := &handlerStub{}
	var output bytes.Buffer
	gateway, err := NewGateway("cli_test", "top-secret", handler, slog.New(slog.NewTextHandler(&output, nil)))
	if err != nil {
		t.Fatal(err)
	}
	event := postReceiveEvent("evt_post_multiple", "p2p", `{"zh_cn":{"content":[[{"tag":"text","text":"compare"}],[{"tag":"img","image_key":"img_first"}],[{"tag":"img","image_key":"img_second"}]]}}`)

	if err := gateway.handleMessage(context.Background(), event); err != nil {
		t.Fatalf("handleMessage() error = %v", err)
	}
	if len(handler.messages) != 0 {
		t.Fatalf("handler calls = %d, want 0", len(handler.messages))
	}
	logged := output.String()
	if !strings.Contains(logged, "ignored feishu post with unsupported image count") || !strings.Contains(logged, "image_count=2") {
		t.Fatalf("missing unsupported post image count log: %s", logged)
	}
	if strings.Contains(logged, "img_first") || strings.Contains(logged, "img_second") || strings.Contains(logged, "compare") {
		t.Fatalf("unsupported post log leaked message content: %s", logged)
	}
}

func TestHandleMessageSynthesizesStableEventID(t *testing.T) {
	handler := &handlerStub{}
	gateway := newTestGateway(t, handler)
	event := messageReceiveEvent("", "p2p", "run tests", false)
	if err := gateway.handleMessage(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if err := gateway.handleMessage(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if len(handler.messages) != 1 || handler.messages[0].EventID != "message:om_message" {
		t.Fatalf("fallback message events = %+v", handler.messages)
	}
}

func TestHandleMessageIgnoresGroupImages(t *testing.T) {
	for _, chatType := range []string{"group", "topic_group"} {
		t.Run(chatType, func(t *testing.T) {
			handler := &handlerStub{}
			gateway := newTestGateway(t, handler)

			if err := gateway.handleMessage(context.Background(), imageReceiveEvent("evt_image_"+chatType, chatType, "img_test")); err != nil {
				t.Fatalf("handleMessage() error = %v", err)
			}
			if len(handler.messages) != 0 {
				t.Fatalf("handler calls = %d, want 0", len(handler.messages))
			}
		})
	}
}

func TestHandleMessageIgnoresGroupPostImages(t *testing.T) {
	for _, chatType := range []string{"group", "topic_group"} {
		t.Run(chatType, func(t *testing.T) {
			handler := &handlerStub{}
			gateway := newTestGateway(t, handler)
			gateway.botOpenID = "ou_bot"
			event := postReceiveEvent("evt_post_"+chatType, chatType, `{"zh_cn":{"content":[[{"tag":"at","user_id":"ou_bot","user_name":"bot"},{"tag":"text","text":" analyze"}],[{"tag":"img","image_key":"img_post_group"}]]}}`)
			key := "@_user_1"
			botOpenID := "ou_bot"
			event.Event.Message.Mentions = []*larkim.MentionEvent{{Key: &key, Id: &larkim.UserId{OpenId: &botOpenID}}}

			if err := gateway.handleMessage(context.Background(), event); err != nil {
				t.Fatalf("handleMessage() error = %v", err)
			}
			if len(handler.messages) != 0 {
				t.Fatalf("handler calls = %d, want 0", len(handler.messages))
			}
		})
	}
}

func TestParseMessageRejectsImageWithoutKey(t *testing.T) {
	gateway := newTestGateway(t, &handlerStub{})
	event := imageReceiveEvent("evt_image_invalid", "p2p", "")

	if _, deliver, err := gateway.parseMessage(event); err == nil || deliver {
		t.Fatalf("parseMessage() deliver = %t, error = %v; want malformed image error", deliver, err)
	}
}

func TestHandleMessageIgnoresUnmentionedGroupText(t *testing.T) {
	handler := &handlerStub{}
	gateway := newTestGateway(t, handler)
	gateway.botOpenID = "ou_bot"

	if err := gateway.handleMessage(context.Background(), messageReceiveEvent("evt_2", "group", "run tests", false)); err != nil {
		t.Fatalf("handleMessage() error = %v", err)
	}
	if len(handler.messages) != 0 {
		t.Fatalf("handler calls = %d, want 0", len(handler.messages))
	}
}

func TestHandleMessageRetriesAfterHandlerError(t *testing.T) {
	handler := &handlerStub{messageErr: errors.New("temporary")}
	gateway := newTestGateway(t, handler)
	event := messageReceiveEvent("evt_retry", "p2p", "run tests", false)

	if err := gateway.handleMessage(context.Background(), event); err == nil {
		t.Fatal("handleMessage() error = nil, want handler error")
	}
	handler.messageErr = nil
	if err := gateway.handleMessage(context.Background(), event); err != nil {
		t.Fatalf("retry handleMessage() error = %v", err)
	}
	if len(handler.messages) != 2 {
		t.Fatalf("handler calls = %d, want 2", len(handler.messages))
	}
}

func TestHandleCardActionParsesValuesAndReturnsToast(t *testing.T) {
	handler := &handlerStub{cardResult: CardActionResult{Toast: "已批准", ToastType: "success"}}
	gateway := newTestGateway(t, handler)
	event := &callback.CardActionTriggerEvent{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "evt_card"}},
		Event: &callback.CardActionTriggerRequest{
			Operator: &callback.Operator{OpenID: "ou_user"},
			Context:  &callback.Context{OpenChatID: "oc_chat", OpenMessageID: "om_card"},
			Action: &callback.CallBackAction{Value: map[string]interface{}{
				"taskId":     "task_1",
				"approvalId": "approval_1",
				"action":     ActionApprove,
			}},
		},
	}

	resp, err := gateway.handleCardAction(context.Background(), event)
	if err != nil {
		t.Fatalf("handleCardAction() error = %v", err)
	}
	if len(handler.actions) != 1 {
		t.Fatalf("handler calls = %d, want 1", len(handler.actions))
	}
	got := handler.actions[0]
	if got.TaskID != "task_1" || got.ApprovalID != "approval_1" || got.Action != ActionApprove || got.SenderOpenID != "ou_user" {
		t.Fatalf("unexpected card action: %+v", got)
	}
	if resp == nil || resp.Toast == nil || resp.Toast.Type != "success" || resp.Toast.Content != "已批准" {
		t.Fatalf("unexpected card response: %+v", resp)
	}
}

func TestHandleCardActionSynthesizesStableEventID(t *testing.T) {
	handler := &handlerStub{cardResult: CardActionResult{Toast: "已批准", ToastType: "success"}}
	gateway := newTestGateway(t, handler)
	event := &callback.CardActionTriggerEvent{Event: &callback.CardActionTriggerRequest{
		Operator: &callback.Operator{OpenID: "ou_user"},
		Context:  &callback.Context{OpenChatID: "oc_chat", OpenMessageID: "om_card"},
		Action: &callback.CallBackAction{Value: map[string]interface{}{
			"taskId": "task_1", "approvalId": "approval_1", "action": ActionApprove,
		}},
	}}
	if _, err := gateway.handleCardAction(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if _, err := gateway.handleCardAction(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if len(handler.actions) != 1 || !strings.HasPrefix(handler.actions[0].EventID, "card:om_card:ou_user:approve:task_1:approval_1") {
		t.Fatalf("fallback card actions = %+v", handler.actions)
	}
}

func TestParseCardActionRequiresCompleteUserInputBinding(t *testing.T) {
	event := &callback.CardActionTriggerEvent{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "evt_choice"}},
		Event: &callback.CardActionTriggerRequest{
			Operator: &callback.Operator{OpenID: "ou_user"},
			Context:  &callback.Context{OpenChatID: "oc_chat", OpenMessageID: "om_card"},
			Action: &callback.CallBackAction{Value: map[string]interface{}{
				"taskId": "task_1", "approvalId": "input_1", "questionId": "scope",
				"optionIndex": "0", "action": ActionChoose,
			}},
		},
	}
	action, ok := parseCardAction(event)
	if !ok {
		t.Fatal("valid user input action was rejected")
	}
	if action.ApprovalID != "input_1" || action.QuestionID != "scope" || action.OptionIndex != "0" || action.Action != ActionChoose {
		t.Fatalf("parsed user input action = %+v", action)
	}

	for _, missing := range []string{"approvalId", "questionId", "optionIndex"} {
		value := event.Event.Action.Value
		original := value[missing]
		delete(value, missing)
		if _, ok := parseCardAction(event); ok {
			t.Fatalf("user input action without %s was accepted", missing)
		}
		value[missing] = original
	}
}

func TestParseCardActionAcceptsTaskBoundResume(t *testing.T) {
	event := &callback.CardActionTriggerEvent{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "evt_resume"}},
		Event: &callback.CardActionTriggerRequest{
			Operator: &callback.Operator{OpenID: "ou_user"},
			Context:  &callback.Context{OpenChatID: "oc_chat", OpenMessageID: "om_resume"},
			Action: &callback.CallBackAction{Value: map[string]interface{}{
				"taskId": "task_1", "action": ActionResume,
			}},
		},
	}
	action, ok := parseCardAction(event)
	if !ok || action.Action != ActionResume || action.TaskID != "task_1" || action.ApprovalID != "" {
		t.Fatalf("parsed resume action = %+v, ok=%v", action, ok)
	}
}

func TestParseCardActionAcceptsTaskCenterActions(t *testing.T) {
	for _, actionName := range []string{ActionTaskStatus, ActionTaskSwitch, ActionTaskCancel} {
		t.Run(actionName, func(t *testing.T) {
			event := &callback.CardActionTriggerEvent{
				EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "evt_" + actionName}},
				Event: &callback.CardActionTriggerRequest{
					Operator: &callback.Operator{OpenID: "ou_user"},
					Context:  &callback.Context{OpenChatID: "oc_chat", OpenMessageID: "om_tasks"},
					Action: &callback.CallBackAction{Value: map[string]interface{}{
						"taskId": "task_1", "action": actionName,
					}},
				},
			}
			action, ok := parseCardAction(event)
			if !ok || action.Action != actionName || action.TaskID != "task_1" || action.ApprovalID != "" {
				t.Fatalf("parsed task-center action = %+v, ok=%v", action, ok)
			}
		})
	}
}

func TestSDKLoggerRedactsAppSecret(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&output, nil))
	sdkLog := &sdkLogger{logger: logger, redact: newRedactor("top-secret")}

	sdkLog.Error(context.Background(), "request failed: top-secret")
	if strings.Contains(output.String(), "top-secret") {
		t.Fatalf("log leaked secret: %s", output.String())
	}
	if !strings.Contains(output.String(), "[REDACTED]") {
		t.Fatalf("log missing redaction marker: %s", output.String())
	}
}

func TestSDKLoggerRedactsConnectionCredentials(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&output, nil))
	sdkLog := &sdkLogger{logger: logger, redact: newRedactor("")}

	sdkLog.Info(context.Background(), "connected to wss://example.test/ws?access_key=session-key&ticket=session-ticket")
	logged := output.String()
	if strings.Contains(logged, "session-key") || strings.Contains(logged, "session-ticket") {
		t.Fatalf("log leaked connection credentials: %s", logged)
	}
	if strings.Count(logged, "[REDACTED]") != 2 {
		t.Fatalf("log did not redact both connection credentials: %s", logged)
	}
}

func newTestGateway(t *testing.T, handler Handler) *Gateway {
	t.Helper()
	gateway, err := NewGateway("cli_test", "top-secret", handler, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}
	return gateway
}

func messageReceiveEvent(eventID, chatType, text string, mentionBot bool) *larkim.P2MessageReceiveV1 {
	event := rawMessageReceiveEvent(eventID, chatType, "text", `{"text":`+quoteJSON(text)+`}`)
	if mentionBot {
		key := "@_user_1"
		botOpenID := "ou_bot"
		event.Event.Message.Mentions = []*larkim.MentionEvent{{Key: &key, Id: &larkim.UserId{OpenId: &botOpenID}}}
	}
	return event
}

func imageReceiveEvent(eventID, chatType, imageKey string) *larkim.P2MessageReceiveV1 {
	return rawMessageReceiveEvent(eventID, chatType, "image", `{"image_key":`+quoteJSON(imageKey)+`}`)
}

func postReceiveEvent(eventID, chatType, content string) *larkim.P2MessageReceiveV1 {
	return rawMessageReceiveEvent(eventID, chatType, "post", content)
}

func rawMessageReceiveEvent(eventID, chatType, messageType, content string) *larkim.P2MessageReceiveV1 {
	chatID := "oc_chat"
	messageID := "om_message"
	openID := "ou_user"
	return &larkim.P2MessageReceiveV1{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: eventID}},
		Event: &larkim.P2MessageReceiveV1Data{
			Sender: &larkim.EventSender{SenderId: &larkim.UserId{OpenId: &openID}},
			Message: &larkim.EventMessage{
				MessageId:   &messageID,
				ChatId:      &chatID,
				ChatType:    &chatType,
				MessageType: &messageType,
				Content:     &content,
			},
		},
	}
}

func quoteJSON(value string) string {
	encoded := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(value)
	return `"` + encoded + `"`
}
