package feishu

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

func TestBuildPermissionsCardRendersAllAuthorizedModes(t *testing.T) {
	content, err := buildPermissionsCard(domain.PermissionsView{
		ID: "permissions-1", Current: domain.PermissionAutoReview, FullAccessAllowed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var card taskCard
	if err := json.Unmarshal([]byte(content), &card); err != nil {
		t.Fatal(err)
	}
	if !card.Config.UpdateMulti || card.Header.Title.Content != "Codex 权限模式" || len(card.Elements) != 3 {
		t.Fatalf("permissions card = %+v", card)
	}
	if !strings.Contains(content, "Full Access 可读写整个宿主机") ||
		!strings.Contains(content, "workspace 白名单不再构成文件边界") {
		t.Fatalf("permissions full access risk missing: %s", content)
	}
	var actions taskCardActionBlock
	if err := json.Unmarshal(card.Elements[1], &actions); err != nil {
		t.Fatal(err)
	}
	wantModes := []domain.PermissionMode{
		domain.PermissionManual,
		domain.PermissionAutoReview,
		domain.PermissionUnattended,
		domain.PermissionFullAccess,
	}
	if len(actions.Actions) != len(wantModes) {
		t.Fatalf("permissions actions = %+v", actions.Actions)
	}
	for index, mode := range wantModes {
		action := actions.Actions[index]
		if action.Value["action"] != ActionPermissions || action.Value["taskId"] != "permissions-1" ||
			action.Value["mode"] != string(mode) {
			t.Fatalf("permissions action %d = %+v", index, action)
		}
		if (mode == domain.PermissionAutoReview) != (action.Type == "primary") {
			t.Fatalf("permissions action %s type = %q", mode, action.Type)
		}
	}
}

func TestBuildPermissionsCardHidesUnauthorizedFullAccess(t *testing.T) {
	content, err := buildPermissionsCard(domain.PermissionsView{
		ID: "permissions-2", Current: domain.PermissionManual, HasActiveTask: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var card taskCard
	if err := json.Unmarshal([]byte(content), &card); err != nil {
		t.Fatal(err)
	}
	if len(card.Elements) != 4 {
		t.Fatalf("permissions card elements = %d, want 4", len(card.Elements))
	}
	var actions taskCardActionBlock
	if err := json.Unmarshal(card.Elements[1], &actions); err != nil {
		t.Fatal(err)
	}
	if len(actions.Actions) != 3 {
		t.Fatalf("permissions actions = %+v", actions.Actions)
	}
	for _, action := range actions.Actions {
		if action.Value["mode"] == string(domain.PermissionFullAccess) {
			t.Fatal("unauthorized Full Access action was rendered")
		}
	}
	if !strings.Contains(content, "当前运行或排队任务保持原权限") ||
		!strings.Contains(content, "Full Access 未获宿主机本地授权") {
		t.Fatalf("permissions card notices missing: %s", content)
	}
}

func TestBuildPermissionsCardAllowsWorkerDefaultMode(t *testing.T) {
	content, err := buildPermissionsCard(domain.PermissionsView{ID: "permissions-default"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content, "Worker 默认/自定义") {
		t.Fatalf("permissions default mode missing: %s", content)
	}
}

func TestBuildPermissionsCardValidatesIdentityAndMode(t *testing.T) {
	if _, err := buildPermissionsCard(domain.PermissionsView{Current: domain.PermissionManual}); err == nil {
		t.Fatal("permissions card without ID was accepted")
	}
	if _, err := buildPermissionsCard(domain.PermissionsView{ID: "permissions-invalid", Current: "invalid"}); err == nil {
		t.Fatal("permissions card with invalid mode was accepted")
	}
}

func TestBuildTaskCardShowsFullAccessPermissionMode(t *testing.T) {
	content, err := buildTaskCard(domain.TaskView{Task: domain.Task{
		ID: "task-full-access", PermissionMode: domain.PermissionFullAccess,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content, "**权限模式**") || !strings.Contains(content, "Full Access（完全访问宿主机）") {
		t.Fatalf("task card permission mode missing: %s", content)
	}
}
