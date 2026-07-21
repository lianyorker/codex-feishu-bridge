package feishu

import (
	"testing"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

func TestParseCardActionAcceptsPermissionMode(t *testing.T) {
	event := permissionsActionEvent(string(domain.PermissionUnattended))
	action, ok := parseCardAction(event)
	if !ok || action.Action != ActionPermissions || action.TaskID != "permissions-1" ||
		action.Mode != domain.PermissionUnattended {
		t.Fatalf("parsed permissions action = %+v, ok=%v", action, ok)
	}
}

func TestParseCardActionRejectsMissingOrInvalidPermissionMode(t *testing.T) {
	for _, mode := range []string{"", "unsafe"} {
		t.Run(mode, func(t *testing.T) {
			if _, ok := parseCardAction(permissionsActionEvent(mode)); ok {
				t.Fatalf("permissions action with mode %q was accepted", mode)
			}
		})
	}
}

func permissionsActionEvent(mode string) *callback.CardActionTriggerEvent {
	return &callback.CardActionTriggerEvent{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "evt_permissions"}},
		Event: &callback.CardActionTriggerRequest{
			Operator: &callback.Operator{OpenID: "ou_user"},
			Context:  &callback.Context{OpenChatID: "oc_chat", OpenMessageID: "om_permissions"},
			Action: &callback.CallBackAction{Value: map[string]interface{}{
				"taskId": "permissions-1", "action": ActionPermissions, "mode": mode,
			}},
		},
	}
}
