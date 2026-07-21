package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	lark "github.com/larksuite/oapi-sdk-go/v3"
)

func TestSendAndUpdatePermissionsCard(t *testing.T) {
	var creates []permissionsCreateRequest
	var patches []patchedCardRequest
	gateway := newPermissionsMessageTestGateway(t, &creates, &patches)
	view := domain.PermissionsView{
		ID: "permissions-1", Current: domain.PermissionManual, FullAccessAllowed: true,
	}

	messageID, err := gateway.SendPermissionsCard(context.Background(), " chat-1 ", view)
	if err != nil || messageID != "om_permissions" {
		t.Fatalf("SendPermissionsCard() = %q, %v", messageID, err)
	}
	if len(creates) != 1 || creates[0].ReceiveID != "chat-1" || creates[0].MsgType != "interactive" ||
		creates[0].UUID != permissionsCardIdempotencyUUID(view.ID) {
		t.Fatalf("permissions create request = %+v", creates)
	}
	view.Current = domain.PermissionUnattended
	if err := gateway.UpdatePermissionsCard(context.Background(), " om_permissions ", view); err != nil {
		t.Fatalf("UpdatePermissionsCard() error = %v", err)
	}
	if len(patches) != 1 || !strings.Contains(patches[0].Content, "无人值守") {
		t.Fatalf("permissions patch requests = %+v", patches)
	}
}

func TestPermissionsCardMessagesValidateIdentifiers(t *testing.T) {
	if _, err := (&Gateway{}).SendPermissionsCard(context.Background(), " ", domain.PermissionsView{}); err == nil {
		t.Fatal("SendPermissionsCard() accepted an empty chat ID")
	}
	if err := (&Gateway{}).UpdatePermissionsCard(context.Background(), " ", domain.PermissionsView{}); err == nil {
		t.Fatal("UpdatePermissionsCard() accepted an empty message ID")
	}
}

type permissionsCreateRequest struct {
	ReceiveID string `json:"receive_id"`
	MsgType   string `json:"msg_type"`
	Content   string `json:"content"`
	UUID      string `json:"uuid"`
}

func newPermissionsMessageTestGateway(
	t *testing.T,
	creates *[]permissionsCreateRequest,
	patches *[]patchedCardRequest,
) *Gateway {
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
			var body permissionsCreateRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatalf("decode permissions create request: %v", err)
			}
			*creates = append(*creates, body)
			return testHTTPResponse(req, http.StatusOK, []byte(`{"code":0,"msg":"success","data":{"message_id":"om_permissions"}}`)), nil
		case "/open-apis/im/v1/messages/om_permissions":
			if req.Method != http.MethodPatch {
				t.Errorf("permissions update method = %s, want PATCH", req.Method)
			}
			var body patchedCardRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatalf("decode permissions update request: %v", err)
			}
			*patches = append(*patches, body)
			return testHTTPResponse(req, http.StatusOK, []byte(`{"code":0,"msg":"success","data":{}}`)), nil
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
