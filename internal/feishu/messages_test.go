package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	lark "github.com/larksuite/oapi-sdk-go/v3"
)

func TestUpdateTaskListCardUsesPatchMessage(t *testing.T) {
	var requests []patchedCardRequest
	gateway := newUpdateTaskListCardTestGateway(t, &requests)
	view := domain.TaskListView{
		ID: "task-list-1", Mode: "active", Page: 1, TotalPages: 1,
		Options: []domain.TaskListOption{{
			TaskID: "task-1", Title: "run tests", Workspace: "main", Status: domain.TaskRunning,
		}},
	}

	if err := gateway.UpdateTaskListCard(context.Background(), " om_task_list ", view); err != nil {
		t.Fatalf("UpdateTaskListCard() error = %v", err)
	}
	if len(requests) != 1 {
		t.Fatalf("task list update requests = %d, want 1", len(requests))
	}
	var card taskCard
	if err := json.Unmarshal([]byte(requests[0].Content), &card); err != nil {
		t.Fatalf("decode task list card content: %v", err)
	}
	if card.Header.Title.Content == "" || len(card.Elements) != 3 {
		t.Fatalf("updated task list card = %+v", card)
	}
}

func TestUpdateTaskListCardValidatesMessageID(t *testing.T) {
	err := (&Gateway{}).UpdateTaskListCard(context.Background(), " ", domain.TaskListView{})
	if err == nil || !strings.Contains(err.Error(), "message ID is required") {
		t.Fatalf("UpdateTaskListCard() error = %v", err)
	}
}

func TestUpdateTaskListCardRejectsAPIError(t *testing.T) {
	var requests []patchedCardRequest
	gateway := newUpdateTaskListCardTestGatewayWithResponse(
		t,
		&requests,
		[]byte(`{"code":230001,"msg":"message not found"}`),
	)
	view := domain.TaskListView{
		ID: "task-list-1", Mode: "active", Page: 1, TotalPages: 1,
		Options: []domain.TaskListOption{{
			TaskID: "task-1", Title: "run tests", Workspace: "main", Status: domain.TaskRunning,
		}},
	}

	err := gateway.UpdateTaskListCard(context.Background(), "om_task_list", view)
	if err == nil || !strings.Contains(err.Error(), "code=230001") {
		t.Fatalf("UpdateTaskListCard() error = %v, want Feishu API code", err)
	}
}

func TestSendTextUsesStableNotificationUUID(t *testing.T) {
	var requests []sentTextRequest
	gateway := newSendTextTestGateway(t, &requests)

	for i := 0; i < 2; i++ {
		if err := gateway.SendText(context.Background(), " chat-1 ", " notification-1 ", "task completed"); err != nil {
			t.Fatalf("SendText() error = %v", err)
		}
	}
	if len(requests) != 2 {
		t.Fatalf("text message requests = %d, want 2", len(requests))
	}
	wantUUID := textMessageIdempotencyUUID("notification-1")
	for _, request := range requests {
		if request.ReceiveID != "chat-1" || request.MsgType != "text" {
			t.Fatalf("text message request = %+v", request)
		}
		if request.UUID != wantUUID {
			t.Fatalf("text message UUID = %q, want %q", request.UUID, wantUUID)
		}
		var content map[string]string
		if err := json.Unmarshal([]byte(request.Content), &content); err != nil {
			t.Fatalf("decode text content: %v", err)
		}
		if content["text"] != "task completed" {
			t.Fatalf("text content = %q", content["text"])
		}
	}
}

func TestSendTextValidatesArguments(t *testing.T) {
	tests := []struct {
		name           string
		chatID         string
		notificationID string
		text           string
	}{
		{name: "missing chat ID", notificationID: "notification-1", text: "done"},
		{name: "missing notification ID", chatID: "chat-1", text: "done"},
		{name: "missing text", chatID: "chat-1", notificationID: "notification-1"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gateway := &Gateway{}
			if err := gateway.SendText(context.Background(), test.chatID, test.notificationID, test.text); err == nil {
				t.Fatal("SendText() error = nil, want argument error")
			}
		})
	}
}

func TestDownloadImage(t *testing.T) {
	want := []byte("image-bytes")
	gateway := newDownloadTestGateway(t, http.StatusOK, want)

	got, err := gateway.DownloadImage(context.Background(), " om_message ", " img_key ", int64(len(want)))
	if err != nil {
		t.Fatalf("DownloadImage() error = %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("DownloadImage() = %q, want %q", got, want)
	}
}

func TestDownloadImageValidatesArguments(t *testing.T) {
	tests := []struct {
		name      string
		messageID string
		imageKey  string
		maxBytes  int64
	}{
		{name: "missing message ID", imageKey: "img_key", maxBytes: 1},
		{name: "missing image key", messageID: "om_message", maxBytes: 1},
		{name: "zero byte limit", messageID: "om_message", imageKey: "img_key"},
		{name: "above hard byte limit", messageID: "om_message", imageKey: "img_key", maxBytes: maxMessageImageBytes + 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gateway := &Gateway{}
			if _, err := gateway.DownloadImage(context.Background(), test.messageID, test.imageKey, test.maxBytes); err == nil {
				t.Fatal("DownloadImage() error = nil, want argument error")
			}
		})
	}
}

func TestDownloadImageRejectsOversizedAndEmptyResponses(t *testing.T) {
	tests := []struct {
		name     string
		body     []byte
		maxBytes int64
	}{
		{name: "oversized", body: []byte("12345"), maxBytes: 4},
		{name: "empty", body: nil, maxBytes: 4},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gateway := newDownloadTestGateway(t, http.StatusOK, test.body)
			if _, err := gateway.DownloadImage(context.Background(), "om_message", "img_key", test.maxBytes); err == nil {
				t.Fatal("DownloadImage() error = nil, want response validation error")
			}
		})
	}
}

func TestDownloadImagePreservesHardLimitError(t *testing.T) {
	gateway := newDownloadTestGatewayWithLimit(t, http.StatusOK, []byte("12345"), 4)

	_, err := gateway.DownloadImage(context.Background(), "om_message", "img_key", 4)
	if !errors.Is(err, ErrImageDownloadTooLarge) {
		t.Fatalf("DownloadImage() error = %v, want ErrImageDownloadTooLarge", err)
	}
}

func TestImageLimitHTTPClientReadsAtMostLimitPlusOneAndCloses(t *testing.T) {
	source := &trackingReadCloser{reader: strings.NewReader("123456789")}
	client := &imageLimitHTTPClient{
		next: httpClientFunc(func(req *http.Request) (*http.Response, error) {
			return testHTTPResponseWithBody(req, http.StatusOK, source), nil
		}),
		maxBytes: 4,
	}
	req, err := http.NewRequest(http.MethodGet, "https://open.feishu.cn/open-apis/im/v1/messages/om_message/resources/img_key?type=image", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(resp.Body)
	if !errors.Is(err, ErrImageDownloadTooLarge) {
		t.Fatalf("ReadAll() error = %v, want ErrImageDownloadTooLarge", err)
	}
	if source.bytesRead != 5 {
		t.Fatalf("underlying bytes read = %d, want limit+1 (5)", source.bytesRead)
	}
	if source.closeCount != 1 {
		t.Fatalf("underlying close count = %d, want 1", source.closeCount)
	}
}

func TestImageLimitHTTPClientDoesNotLimitOtherFeishuRequests(t *testing.T) {
	source := &trackingReadCloser{reader: strings.NewReader("123456789")}
	client := &imageLimitHTTPClient{
		next: httpClientFunc(func(req *http.Request) (*http.Response, error) {
			return testHTTPResponseWithBody(req, http.StatusOK, source), nil
		}),
		maxBytes: 4,
	}
	req, err := http.NewRequest(http.MethodGet, "https://open.feishu.cn/open-apis/bot/v3/info", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if got := string(content); got != "123456789" {
		t.Fatalf("response body = %q, want complete non-resource response", got)
	}
	if source.bytesRead != 9 {
		t.Fatalf("underlying bytes read = %d, want 9", source.bytesRead)
	}
	if source.closeCount != 0 {
		t.Fatalf("non-resource body closed early %d times", source.closeCount)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadImageRejectsAPIError(t *testing.T) {
	gateway := newDownloadTestGateway(t, http.StatusBadRequest, []byte(`{"code":234003,"msg":"file not in message"}`))

	_, err := gateway.DownloadImage(context.Background(), "om_message", "img_key", 1024)
	if err == nil || !strings.Contains(err.Error(), "code=234003") {
		t.Fatalf("DownloadImage() error = %v, want Feishu API code", err)
	}
}

func TestDownloadImageRejectsNonOKStatus(t *testing.T) {
	gateway := newDownloadTestGateway(t, http.StatusPartialContent, []byte(`{}`))

	_, err := gateway.DownloadImage(context.Background(), "om_message", "img_key", 1024)
	if err == nil || !strings.Contains(err.Error(), "HTTP status 206") {
		t.Fatalf("DownloadImage() error = %v, want HTTP status error", err)
	}
}

func TestIdempotencyUUIDsAreStableAndScoped(t *testing.T) {
	reply := replyIdempotencyUUID("om_message_1")
	if got := replyIdempotencyUUID("om_message_1"); got != reply {
		t.Fatalf("reply UUID changed between retries: %q != %q", got, reply)
	}
	task := taskCardIdempotencyUUID("task_1")
	if got := taskCardIdempotencyUUID("task_1"); got != task {
		t.Fatalf("task card UUID changed between retries: %q != %q", got, task)
	}
	if reply == task {
		t.Fatal("reply and task card UUID namespaces must differ")
	}
	textMessage := textMessageIdempotencyUUID("notification_1")
	if got := textMessageIdempotencyUUID("notification_1"); got != textMessage {
		t.Fatalf("text message UUID changed between retries: %q != %q", got, textMessage)
	}
	if textMessage == reply || textMessage == task {
		t.Fatal("text message UUID namespace must differ from reply and task card")
	}
	if reply == replyIdempotencyUUID("om_message_2") {
		t.Fatal("different message IDs produced the same UUID")
	}
	if textMessage == textMessageIdempotencyUUID("notification_2") {
		t.Fatal("different notification IDs produced the same UUID")
	}
	for _, uuid := range []string{reply, task, textMessage} {
		if len(uuid) != 36 || uuid[8] != '-' || uuid[13] != '-' || uuid[18] != '-' || uuid[23] != '-' {
			t.Fatalf("invalid UUID format: %q", uuid)
		}
		if uuid[14] != '5' {
			t.Fatalf("UUID version = %q, want 5: %q", uuid[14], uuid)
		}
		if !strings.Contains("89ab", string(uuid[19])) {
			t.Fatalf("invalid UUID variant: %q", uuid)
		}
	}
}

func TestWithAPITimeoutUsesTenSecondsWithoutParentDeadline(t *testing.T) {
	before := time.Now().Add(apiTimeout - time.Second)
	ctx, cancel := withAPITimeout(context.Background())
	defer cancel()
	after := time.Now().Add(apiTimeout + time.Second)

	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("API context has no deadline")
	}
	if deadline.Before(before) || deadline.After(after) {
		t.Fatalf("API deadline = %v, want approximately %v", deadline, apiTimeout)
	}
}

func TestWithAPITimeoutRespectsShorterParentDeadline(t *testing.T) {
	parentDeadline := time.Now().Add(2 * time.Second)
	parent, parentCancel := context.WithDeadline(context.Background(), parentDeadline)
	defer parentCancel()
	ctx, cancel := withAPITimeout(parent)
	defer cancel()

	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("API context has no deadline")
	}
	if deadline.After(parentDeadline) {
		t.Fatalf("API deadline %v exceeds parent deadline %v", deadline, parentDeadline)
	}
}

type httpClientFunc func(*http.Request) (*http.Response, error)

func (f httpClientFunc) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

type sentTextRequest struct {
	ReceiveID string `json:"receive_id"`
	MsgType   string `json:"msg_type"`
	Content   string `json:"content"`
	UUID      string `json:"uuid"`
}

type patchedCardRequest struct {
	Content string `json:"content"`
}

func newUpdateTaskListCardTestGateway(t *testing.T, requests *[]patchedCardRequest) *Gateway {
	return newUpdateTaskListCardTestGatewayWithResponse(
		t,
		requests,
		[]byte(`{"code":0,"msg":"success","data":{}}`),
	)
}

func newUpdateTaskListCardTestGatewayWithResponse(t *testing.T, requests *[]patchedCardRequest, response []byte) *Gateway {
	t.Helper()
	const (
		appSecret   = "test-secret"
		accessToken = "tenant-token"
	)
	client := httpClientFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			return testHTTPResponse(req, http.StatusOK, []byte(`{"code":0,"tenant_access_token":"`+accessToken+`","expire":7200}`)), nil
		case "/open-apis/im/v1/messages/om_task_list":
			if req.Method != http.MethodPatch {
				t.Errorf("message method = %s, want PATCH", req.Method)
			}
			if got := req.Header.Get("Authorization"); got != "Bearer "+accessToken {
				t.Errorf("Authorization = %q, want tenant access token", got)
			}
			var body patchedCardRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatalf("decode task list update request: %v", err)
			}
			*requests = append(*requests, body)
			return testHTTPResponse(req, http.StatusOK, response), nil
		default:
			t.Errorf("unexpected Feishu request path: %s", req.URL.Path)
			return testHTTPResponse(req, http.StatusNotFound, []byte(`{"code":404,"msg":"not found"}`)), nil
		}
	})
	api := lark.NewClient(
		"cli_"+strings.ReplaceAll(t.Name(), "/", "_"),
		appSecret,
		lark.WithHttpClient(client),
	)
	return &Gateway{api: api, redact: newRedactor(appSecret)}
}

func newSendTextTestGateway(t *testing.T, requests *[]sentTextRequest) *Gateway {
	t.Helper()
	const (
		appSecret   = "test-secret"
		accessToken = "tenant-token"
	)
	client := httpClientFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			return testHTTPResponse(req, http.StatusOK, []byte(`{"code":0,"tenant_access_token":"`+accessToken+`","expire":7200}`)), nil
		case "/open-apis/im/v1/messages":
			if req.Method != http.MethodPost {
				t.Errorf("message method = %s, want POST", req.Method)
			}
			if got := req.URL.Query().Get("receive_id_type"); got != "chat_id" {
				t.Errorf("receive_id_type = %q, want chat_id", got)
			}
			if got := req.Header.Get("Authorization"); got != "Bearer "+accessToken {
				t.Errorf("Authorization = %q, want tenant access token", got)
			}
			var body sentTextRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatalf("decode text message request: %v", err)
			}
			*requests = append(*requests, body)
			return testHTTPResponse(req, http.StatusOK, []byte(`{"code":0,"msg":"success","data":{"message_id":"om_text"}}`)), nil
		default:
			t.Errorf("unexpected Feishu request path: %s", req.URL.Path)
			return testHTTPResponse(req, http.StatusNotFound, []byte(`{"code":404,"msg":"not found"}`)), nil
		}
	})
	api := lark.NewClient(
		"cli_"+strings.ReplaceAll(t.Name(), "/", "_"),
		appSecret,
		lark.WithHttpClient(client),
	)
	return &Gateway{api: api, redact: newRedactor(appSecret)}
}

func newDownloadTestGateway(t *testing.T, resourceStatus int, resourceBody []byte) *Gateway {
	return newDownloadTestGatewayWithLimit(t, resourceStatus, resourceBody, maxMessageImageBytes)
}

func newDownloadTestGatewayWithLimit(t *testing.T, resourceStatus int, resourceBody []byte, imageLimit int64) *Gateway {
	t.Helper()
	const (
		appSecret   = "test-secret"
		accessToken = "tenant-token"
	)
	client := httpClientFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			return testHTTPResponse(req, http.StatusOK, []byte(`{"code":0,"tenant_access_token":"`+accessToken+`","expire":7200}`)), nil
		case "/open-apis/im/v1/messages/om_message/resources/img_key":
			if got := req.URL.Query().Get("type"); got != "image" {
				t.Errorf("resource type = %q, want image", got)
			}
			if got := req.Header.Get("Authorization"); got != "Bearer "+accessToken {
				t.Errorf("Authorization = %q, want tenant access token", got)
			}
			resp := testHTTPResponse(req, resourceStatus, resourceBody)
			if resourceStatus == http.StatusOK {
				resp.Header.Set("Content-Type", "image/png")
			}
			return resp, nil
		default:
			t.Errorf("unexpected Feishu request path: %s", req.URL.Path)
			return testHTTPResponse(req, http.StatusNotFound, []byte(`{"code":404,"msg":"not found"}`)), nil
		}
	})
	api := lark.NewClient(
		"cli_"+strings.ReplaceAll(t.Name(), "/", "_"),
		appSecret,
		lark.WithHttpClient(&imageLimitHTTPClient{next: client, maxBytes: imageLimit}),
	)
	return &Gateway{api: api, redact: newRedactor(appSecret)}
}

func testHTTPResponse(req *http.Request, status int, body []byte) *http.Response {
	return testHTTPResponseWithBody(req, status, io.NopCloser(bytes.NewReader(body)))
}

func testHTTPResponseWithBody(req *http.Request, status int, body io.ReadCloser) *http.Response {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	header.Set("X-Tt-Logid", "request_test")
	return &http.Response{
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode: status,
		Header:     header,
		Body:       body,
		Request:    req,
	}
}

type trackingReadCloser struct {
	reader     io.Reader
	bytesRead  int64
	closeCount int
}

func (r *trackingReadCloser) Read(buffer []byte) (int, error) {
	read, err := r.reader.Read(buffer)
	r.bytesRead += int64(read)
	return read, err
}

func (r *trackingReadCloser) Close() error {
	r.closeCount++
	return nil
}
