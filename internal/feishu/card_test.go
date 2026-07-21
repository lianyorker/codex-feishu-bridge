package feishu

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

func TestBuildTaskCardIncludesApprovalActionsAndUpdateFlag(t *testing.T) {
	content, err := buildTaskCard(domain.TaskView{
		Task: domain.Task{
			ID:        "task_1",
			Workspace: "main",
			Prompt:    "run tests",
			Status:    domain.TaskWaitingApproval,
		},
		Approval: &domain.Approval{
			ID:     "approval_1",
			TaskID: "task_1",
			Title:  "Execute command",
			Detail: "go test ./...",
		},
	})
	if err != nil {
		t.Fatalf("buildTaskCard() error = %v", err)
	}

	var card taskCard
	if err := json.Unmarshal([]byte(content), &card); err != nil {
		t.Fatalf("decode task card: %v", err)
	}
	if !card.Config.UpdateMulti {
		t.Fatal("task card update_multi = false, want true")
	}
	if card.Header.Template != "orange" {
		t.Fatalf("header template = %q, want orange", card.Header.Template)
	}
	if len(card.Elements) == 0 {
		t.Fatal("task card has no elements")
	}

	var actions taskCardActionBlock
	if err := json.Unmarshal(card.Elements[len(card.Elements)-1], &actions); err != nil {
		t.Fatalf("decode task card actions: %v", err)
	}
	if actions.Tag != "action" || len(actions.Actions) != 2 {
		t.Fatalf("unexpected actions: %+v", actions)
	}
	if actions.Actions[0].Value["action"] != ActionApprove || actions.Actions[1].Value["action"] != ActionReject {
		t.Fatalf("unexpected callback actions: %+v", actions.Actions)
	}
	for _, action := range actions.Actions {
		if action.Value["taskId"] != "task_1" || action.Value["approvalId"] != "approval_1" {
			t.Fatalf("callback identity missing: %+v", action.Value)
		}
	}
}

func TestBuildTaskCardRejectsTruncatedApprovalDetail(t *testing.T) {
	view := domain.TaskView{
		Task: domain.Task{ID: "task_approval_detail", Workspace: "main", Status: domain.TaskWaitingApproval},
		Approval: &domain.Approval{
			ID:     "approval_detail",
			TaskID: "task_approval_detail",
			Detail: strings.Repeat("x", domain.MaxApprovalDetailRunes+1),
		},
	}
	if _, err := buildTaskCard(view); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("buildTaskCard() error = %v, want full-display rejection", err)
	}
	view.Approval.Detail = strings.Repeat("x", domain.MaxApprovalDetailRunes)
	content, err := buildTaskCard(view)
	if err != nil {
		t.Fatalf("buildTaskCard() exact limit error = %v", err)
	}
	if !strings.Contains(content, view.Approval.Detail) || strings.Contains(content, "[truncated]") {
		t.Fatal("approval detail was not rendered verbatim")
	}
}

func TestBuildTaskCardAddsStatusAndCancelForActiveTask(t *testing.T) {
	content, err := buildTaskCard(domain.TaskView{Task: domain.Task{
		ID:     "task_2",
		Status: domain.TaskRunning,
	}})
	if err != nil {
		t.Fatalf("buildTaskCard() error = %v", err)
	}
	var card taskCard
	if err := json.Unmarshal([]byte(content), &card); err != nil {
		t.Fatal(err)
	}
	var actions taskCardActionBlock
	if err := json.Unmarshal(card.Elements[len(card.Elements)-1], &actions); err != nil {
		t.Fatal(err)
	}
	if len(actions.Actions) != 2 || actions.Actions[0].Value["action"] != ActionTaskStatus ||
		actions.Actions[1].Value["action"] != ActionCancel {
		t.Fatalf("unexpected actions: %+v", actions.Actions)
	}
}

func TestBuildTaskCardRendersBoundUserInputOptions(t *testing.T) {
	content, err := buildTaskCard(domain.TaskView{
		Task: domain.Task{ID: "task_input", Workspace: "main", Prompt: "choose", Status: domain.TaskWaitingApproval},
		UserInput: &domain.UserInputPrompt{
			ID: "input_1", TaskID: "task_input", QuestionID: "scope", Header: "范围",
			Question: "选择处理范围", QuestionNumber: 1, QuestionCount: 2,
			Options: []domain.UserInputOption{
				{Label: "当前文件", Description: "只修改当前文件"},
				{Label: "整个模块", Description: "修改模块内相关文件"},
			},
		},
	})
	if err != nil {
		t.Fatalf("buildTaskCard() error = %v", err)
	}
	if !strings.Contains(content, "等待选择") || !strings.Contains(content, "需要选择（1/2）") || !strings.Contains(content, "选择处理范围") {
		t.Fatalf("user input card content = %s", content)
	}
	var card taskCard
	if err := json.Unmarshal([]byte(content), &card); err != nil {
		t.Fatal(err)
	}
	var actions taskCardActionBlock
	if err := json.Unmarshal(card.Elements[len(card.Elements)-1], &actions); err != nil {
		t.Fatal(err)
	}
	if len(actions.Actions) != 3 {
		t.Fatalf("user input actions = %+v", actions.Actions)
	}
	for index, action := range actions.Actions[:2] {
		if action.Value["action"] != ActionChoose || action.Value["taskId"] != "task_input" ||
			action.Value["approvalId"] != "input_1" || action.Value["questionId"] != "scope" ||
			action.Value["optionIndex"] != fmt.Sprintf("%d", index) {
			t.Fatalf("option action %d = %+v", index, action.Value)
		}
	}
	if actions.Actions[2].Value["action"] != ActionCancel || actions.Actions[2].Value["taskId"] != "task_input" {
		t.Fatalf("cancel action = %+v", actions.Actions[2].Value)
	}
}

func TestFormatLarkMarkdownConvertsCodexOutputForMobile(t *testing.T) {
	input := "# 会话进度\n\n" +
		"| 会话 | 当前进度 | 状态 |\n" +
		"| --- | --- | --- |\n" +
		"| `修复测试` | 正在验证补丁 | **运行中** |\n" +
		"| `模块盘点` | 已生成报告 | **已完成** |\n\n" +
		"- 已读取项目\n" +
		"- [x] 已运行测试\n" +
		"> 等待下一步"

	got := formatLarkMarkdown(input)
	for _, want := range []string{
		"**会话进度**",
		"**`修复测试`**",
		"当前进度：正在验证补丁",
		"状态：**运行中**",
		"• 已读取项目",
		"• ■ 已运行测试",
		"▌ 等待下一步",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("formatLarkMarkdown() missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "| ---") || strings.Contains(got, `\*\*`) {
		t.Fatalf("formatLarkMarkdown() retained raw table or escaped emphasis:\n%s", got)
	}
}

func TestFormatLarkMarkdownSanitizesLarkTags(t *testing.T) {
	got := formatLarkMarkdown("<at id=all>everyone</at>")
	if strings.Contains(got, "<at") || !strings.Contains(got, "&lt;at") {
		t.Fatalf("formatLarkMarkdown() did not sanitize lark tag: %q", got)
	}
}

func TestBuildTaskCardFormatsSummaryInsteadOfEscapingMarkdown(t *testing.T) {
	createdAt := time.Date(2026, 7, 12, 3, 0, 0, 0, time.Local)
	content, err := buildTaskCard(domain.TaskView{Task: domain.Task{
		ID:        "task_result",
		Workspace: "main",
		Status:    domain.TaskCompleted,
		Summary:   "## 结果\n\n- **测试通过**\n- 使用 `go test ./...`",
		CreatedAt: createdAt,
		UpdatedAt: createdAt.Add(time.Minute + 23*time.Second),
	}})
	if err != nil {
		t.Fatal(err)
	}
	var card taskCard
	if err := json.Unmarshal([]byte(content), &card); err != nil {
		t.Fatal(err)
	}
	encoded := string(content)
	if !strings.Contains(encoded, `**测试通过**`) || !strings.Contains(encoded, "• 使用 `go test ./...`") {
		t.Fatalf("task card did not preserve supported result formatting: %s", encoded)
	}
	if !strings.Contains(encoded, `**结果（耗时 1分23秒）**`) {
		t.Fatalf("task card did not include elapsed time in result label: %s", encoded)
	}
}

func TestBuildTaskCardLabelsRunningSummaryAsProgress(t *testing.T) {
	content, err := buildTaskCard(domain.TaskView{Task: domain.Task{
		ID: "task_progress", Status: domain.TaskRunning, Summary: "正在运行测试",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content, `**进度**`) || strings.Contains(content, `**结果**`) {
		t.Fatalf("running task card has wrong summary label: %s", content)
	}
}

func TestBuildResumeCardUsesTaskBoundActionsWithoutThreadIDs(t *testing.T) {
	content, err := buildResumeCard(domain.ResumeView{
		ID: "resume_1", Workspace: "main",
		Options: []domain.ResumeOption{
			{TaskID: "task_new", Prompt: "new session", Summary: "done", Status: domain.TaskCompleted, UpdatedAt: time.Now()},
			{TaskID: "task_old", Prompt: "old session", Status: domain.TaskInterrupted, UpdatedAt: time.Now().Add(-time.Hour)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(content, "thread") {
		t.Fatalf("resume card exposed a thread identifier: %s", content)
	}
	var card taskCard
	if err := json.Unmarshal([]byte(content), &card); err != nil {
		t.Fatal(err)
	}
	if card.Config.UpdateMulti || len(card.Elements) != 5 {
		t.Fatalf("resume card = %+v", card)
	}
	for index, elementIndex := range []int{2, 4} {
		var actions taskCardActionBlock
		if err := json.Unmarshal(card.Elements[elementIndex], &actions); err != nil {
			t.Fatal(err)
		}
		wantTaskID := []string{"task_new", "task_old"}[index]
		if len(actions.Actions) != 1 || len(actions.Actions[0].Value) != 2 ||
			actions.Actions[0].Text.Content != fmt.Sprintf("选择会话 %d", index+1) ||
			actions.Actions[0].Value["action"] != ActionResume || actions.Actions[0].Value["taskId"] != wantTaskID {
			t.Fatalf("resume action %d = %+v", index, actions.Actions)
		}
	}
}

func TestBuildTaskListCardHidesIDsAndRendersMobileActions(t *testing.T) {
	now := time.Now()
	content, err := buildTaskListCard(domain.TaskListView{
		ID: "task-list-1", Mode: "all", Page: 1, TotalPages: 2,
		Options: []domain.TaskListOption{
			{
				TaskID: "task_running_secret", Title: "background build", Prompt: "background build",
				Workspace: "main", Status: domain.TaskQueued, UpdatedAt: now,
				Selected: true, CanSwitch: true, CanCancel: true,
			},
			{
				TaskID: "task_done_secret", Title: "finished checks", Prompt: "run all checks", Summary: "all passed",
				Workspace: "other", Status: domain.TaskCompleted, UpdatedAt: now.Add(-time.Minute), CanSwitch: true,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var card taskCard
	if err := json.Unmarshal([]byte(content), &card); err != nil {
		t.Fatal(err)
	}
	if card.Config.UpdateMulti || card.Header.Title.Content != "Codex 任务中心" || len(card.Elements) != 5 {
		t.Fatalf("task list card = %+v", card)
	}
	for _, elementIndex := range []int{0, 1, 3} {
		var row taskCardDiv
		if err := json.Unmarshal(card.Elements[elementIndex], &row); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(row.Text.Content, "task_running_secret") || strings.Contains(row.Text.Content, "task_done_secret") {
			t.Fatalf("visible task list row exposed task ID: %s", row.Text.Content)
		}
	}
	var runningActions taskCardActionBlock
	if err := json.Unmarshal(card.Elements[2], &runningActions); err != nil {
		t.Fatal(err)
	}
	wantRunning := []string{ActionTaskSwitch, ActionTaskStatus, ActionTaskCancel}
	if len(runningActions.Actions) != len(wantRunning) {
		t.Fatalf("running task actions = %+v", runningActions.Actions)
	}
	for index, want := range wantRunning {
		if runningActions.Actions[index].Value["action"] != want ||
			runningActions.Actions[index].Value["taskId"] != "task_running_secret" {
			t.Fatalf("running task action %d = %+v", index, runningActions.Actions[index])
		}
	}
	var completedActions taskCardActionBlock
	if err := json.Unmarshal(card.Elements[4], &completedActions); err != nil {
		t.Fatal(err)
	}
	if len(completedActions.Actions) != 2 || completedActions.Actions[0].Value["action"] != ActionTaskSwitch ||
		completedActions.Actions[1].Value["action"] != ActionTaskStatus {
		t.Fatalf("completed task actions = %+v", completedActions.Actions)
	}
	if !strings.Contains(content, "启动中") || !strings.Contains(content, "当前会话") || !strings.Contains(content, "all passed") {
		t.Fatalf("task list content = %s", content)
	}
}

func TestBuildTaskListCardSanitizesLarkTags(t *testing.T) {
	content, err := buildTaskListCard(domain.TaskListView{
		ID: "task-list-tags", Mode: "all", Page: 1, TotalPages: 1,
		Options: []domain.TaskListOption{{
			TaskID: "task-tags", Title: "<at id=all>everyone</at>",
			Prompt: "run <at id=ou_attacker>mention</at>", Workspace: "<a href=https://example.invalid>main</a>",
			Status: domain.TaskRunning,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var card taskCard
	if err := json.Unmarshal([]byte(content), &card); err != nil {
		t.Fatal(err)
	}
	var row taskCardDiv
	if err := json.Unmarshal(card.Elements[1], &row); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row.Text.Content, "<at") || strings.Contains(row.Text.Content, "<a href") ||
		!strings.Contains(row.Text.Content, "&lt;at") || !strings.Contains(row.Text.Content, "&lt;a href") {
		t.Fatalf("task list card contains unsafe Lark tags: %s", row.Text.Content)
	}
}

func TestBuildTaskListCardRejectsDuplicateTaskIDs(t *testing.T) {
	view := domain.TaskListView{
		ID: "task-list-duplicate", Mode: "active", Page: 1, TotalPages: 1,
		Options: []domain.TaskListOption{
			{TaskID: "task_same", Title: "one", Workspace: "main", Status: domain.TaskRunning},
			{TaskID: "task_same", Title: "two", Workspace: "main", Status: domain.TaskRunning},
		},
	}
	if _, err := buildTaskListCard(view); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate task list error = %v", err)
	}
}

func TestFormatElapsed(t *testing.T) {
	tests := []struct {
		name     string
		duration time.Duration
		want     string
	}{
		{name: "sub-second", duration: 500 * time.Millisecond, want: "不到1秒"},
		{name: "seconds", duration: 42 * time.Second, want: "42秒"},
		{name: "minutes", duration: time.Minute + 5*time.Second, want: "1分5秒"},
		{name: "hours", duration: time.Hour + 2*time.Minute + 3*time.Second, want: "1小时2分3秒"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := formatElapsed(test.duration); got != test.want {
				t.Fatalf("formatElapsed(%s) = %q, want %q", test.duration, got, test.want)
			}
		})
	}
}
