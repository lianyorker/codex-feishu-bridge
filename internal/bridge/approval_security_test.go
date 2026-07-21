package bridge

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/codex"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

func TestServiceDeclinesFileApprovalContainingSensitivePatch(t *testing.T) {
	tests := []struct {
		name   string
		secret string
		diff   string
	}{
		{name: "token assignment", secret: "super-secret-value", diff: "+token=super-secret-value"},
		{name: "provider environment key", secret: "aws-secret-value", diff: "+AWS_SECRET_ACCESS_KEY=aws-secret-value"},
		{name: "private key", secret: "BEGIN OPENSSH PRIVATE KEY", diff: "+-----BEGIN OPENSSH PRIVATE KEY-----\n+private-key-body"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newEdgeFixture(t, time.Minute)
			task := fixture.startTask(t, "sensitive-file-approval-"+strings.ReplaceAll(test.name, " ", "-"))
			itemID := "sensitive-file-item"
			path := filepath.Join(fixture.workspace, "config.txt")
			fixture.client.events <- codex.Event{
				Kind:   codex.EventNotification,
				Method: "item/fileChange/patchUpdated",
				Params: rawJSON(t, map[string]any{
					"threadId": task.ThreadID,
					"turnId":   task.TurnID,
					"itemId":   itemID,
					"changes": []any{map[string]any{
						"path": path,
						"diff": "@@ -0,0 +1 @@\n" + test.diff + "\n",
						"kind": map[string]any{"type": "add"},
					}},
				}),
			}
			waitFor(t, func() bool {
				runtime := fixture.service.runtimeForTask(task.ID)
				if runtime == nil {
					return false
				}
				runtime.mu.Lock()
				defer runtime.mu.Unlock()
				return strings.Contains(runtime.patches[itemID], test.secret)
			})

			probe := newApprovalProbe(t, "sensitive-file-request", codex.MethodFileApproval, map[string]any{
				"threadId":  task.ThreadID,
				"turnId":    task.TurnID,
				"itemId":    itemID,
				"cwd":       fixture.workspace,
				"grantRoot": fixture.workspace,
			})
			fixture.client.events <- probe.event
			if decision := probe.decision(t); decision != "decline" {
				t.Fatalf("sensitive file approval decision = %q, want decline", decision)
			}
			if got := fixture.service.approvalCount(); got != 0 {
				t.Fatalf("sensitive file approval count = %d, want 0", got)
			}
			fixture.messenger.mu.Lock()
			updates := append([]domain.TaskView(nil), fixture.messenger.updates...)
			fixture.messenger.mu.Unlock()
			for _, view := range updates {
				if view.Approval != nil || strings.Contains(fmt.Sprint(view), test.secret) {
					t.Fatalf("sensitive file approval leaked to task card: %+v", view)
				}
			}
			fixture.completeTask(t, domain.TaskCompleted)
		})
	}
}
