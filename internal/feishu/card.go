package feishu

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

type taskCard struct {
	Config   taskCardConfig    `json:"config"`
	Header   taskCardHeader    `json:"header"`
	Elements []json.RawMessage `json:"elements"`
}

type taskCardConfig struct {
	WideScreenMode bool `json:"wide_screen_mode"`
	UpdateMulti    bool `json:"update_multi"`
}

type taskCardHeader struct {
	Template string       `json:"template"`
	Title    taskCardText `json:"title"`
}

type taskCardText struct {
	Tag     string `json:"tag"`
	Content string `json:"content"`
}

type taskCardDiv struct {
	Tag  string       `json:"tag"`
	Text taskCardText `json:"text"`
}

type taskCardActionBlock struct {
	Tag     string           `json:"tag"`
	Actions []taskCardButton `json:"actions"`
}

type taskCardButton struct {
	Tag   string            `json:"tag"`
	Text  taskCardText      `json:"text"`
	Type  string            `json:"type,omitempty"`
	Value map[string]string `json:"value"`
}

func buildTaskCard(view domain.TaskView) (string, error) {
	if strings.TrimSpace(view.Task.ID) == "" {
		return "", errors.New("task card task ID is required")
	}
	if view.Approval != nil && utf8.RuneCountInString(view.Approval.Detail) > domain.MaxApprovalDetailRunes {
		return "", errors.New("task card approval detail is too long to display in full")
	}
	statusLabel, template := taskStatusPresentation(view.Task.Status)
	if view.Task.Status == domain.TaskWaitingApproval && view.UserInput != nil {
		statusLabel = "等待选择"
	}
	card := taskCard{
		Config: taskCardConfig{WideScreenMode: true, UpdateMulti: true},
		Header: taskCardHeader{
			Template: template,
			Title:    taskCardText{Tag: "plain_text", Content: "Codex 任务 · " + statusLabel},
		},
	}

	details := []string{
		"**工作区**\n" + escapeMarkdown(truncateRunes(view.Task.Workspace, 256)),
		"**状态**\n" + statusLabel,
	}
	if view.Task.PermissionMode != "" {
		permissionLabel, ok := permissionModeLabel(view.Task.PermissionMode)
		if !ok {
			permissionLabel = "Worker 自定义"
		}
		if view.Task.PermissionMode == domain.PermissionFullAccess {
			permissionLabel = "Full Access（完全访问宿主机）"
		}
		details = append(details, "**权限模式**\n"+permissionLabel)
	}
	details = append(details, "**请求**\n"+escapeMarkdown(truncateRunes(view.Task.Prompt, 1200)))
	if view.Task.Summary != "" {
		details = append(details, "**"+taskResultLabel(view.Task)+"**\n"+truncateLarkMarkdown(formatLarkMarkdown(view.Task.Summary), 3000))
	}
	if view.Task.Error != "" {
		details = append(details, "**错误**\n"+escapeMarkdown(truncateRunes(view.Task.Error, 2000)))
	}
	if view.Approval != nil {
		details = append(details,
			"**待审批**\n"+escapeMarkdown(truncateRunes(view.Approval.Title, 300)),
			"**详情**\n"+escapeMarkdown(view.Approval.Detail),
		)
	}
	if view.UserInput != nil {
		input := view.UserInput
		details = append(details,
			fmt.Sprintf("**需要选择（%d/%d）**\n%s", input.QuestionNumber, input.QuestionCount, escapeMarkdown(input.Header)),
			"**问题**\n"+escapeMarkdown(input.Question),
		)
		options := make([]string, 0, len(input.Options))
		for index, option := range input.Options {
			options = append(options, fmt.Sprintf("%d. **%s**\n%s", index+1, escapeMarkdown(option.Label), escapeMarkdown(option.Description)))
		}
		details = append(details, "**选项**\n"+strings.Join(options, "\n"))
	}
	for _, detail := range details {
		element, err := json.Marshal(taskCardDiv{
			Tag:  "div",
			Text: taskCardText{Tag: "lark_md", Content: detail},
		})
		if err != nil {
			return "", fmt.Errorf("encode task card detail: %w", err)
		}
		card.Elements = append(card.Elements, element)
	}

	buttons := taskCardButtons(view)
	if len(buttons) > 0 {
		element, err := json.Marshal(taskCardActionBlock{Tag: "action", Actions: buttons})
		if err != nil {
			return "", fmt.Errorf("encode task card actions: %w", err)
		}
		card.Elements = append(card.Elements, element)
	}

	encoded, err := json.Marshal(card)
	if err != nil {
		return "", fmt.Errorf("encode task card: %w", err)
	}
	return string(encoded), nil
}

func buildResumeCard(view domain.ResumeView) (string, error) {
	if strings.TrimSpace(view.ID) == "" {
		return "", errors.New("resume card ID is required")
	}
	if strings.TrimSpace(view.Workspace) == "" {
		return "", errors.New("resume card workspace is required")
	}
	if len(view.Options) == 0 || len(view.Options) > 10 {
		return "", errors.New("resume card must contain 1-10 options")
	}
	card := taskCard{
		Config: taskCardConfig{WideScreenMode: true, UpdateMulti: false},
		Header: taskCardHeader{
			Template: "blue",
			Title:    taskCardText{Tag: "plain_text", Content: "选择 Codex 会话"},
		},
	}
	intro, err := json.Marshal(taskCardDiv{
		Tag:  "div",
		Text: taskCardText{Tag: "lark_md", Content: "**当前项目**\n" + escapeMarkdown(truncateRunes(view.Workspace, 256))},
	})
	if err != nil {
		return "", fmt.Errorf("encode resume card workspace: %w", err)
	}
	card.Elements = append(card.Elements, intro)

	seen := make(map[string]struct{}, len(view.Options))
	for index, option := range view.Options {
		if strings.TrimSpace(option.TaskID) == "" {
			return "", errors.New("resume card option task ID is required")
		}
		if _, exists := seen[option.TaskID]; exists {
			return "", fmt.Errorf("resume card contains duplicate task ID %q", option.TaskID)
		}
		seen[option.TaskID] = struct{}{}
		prompt := strings.TrimSpace(option.Prompt)
		if prompt == "" {
			prompt = "未命名会话"
		}
		status, _ := taskStatusPresentation(option.Status)
		updatedAt := "时间未知"
		if !option.UpdatedAt.IsZero() {
			updatedAt = option.UpdatedAt.Local().Format("2006-01-02 15:04")
		}
		detail := fmt.Sprintf("**%d. %s**\n%s · %s", index+1, escapeMarkdown(truncateRunes(prompt, 160)), status, updatedAt)
		if strings.TrimSpace(option.Summary) != "" {
			detail += "\n" + truncateLarkMarkdown(formatLarkMarkdown(option.Summary), 300)
		}
		row, err := json.Marshal(taskCardDiv{
			Tag:  "div",
			Text: taskCardText{Tag: "lark_md", Content: detail},
		})
		if err != nil {
			return "", fmt.Errorf("encode resume card option: %w", err)
		}
		card.Elements = append(card.Elements, row)
		buttonType := "default"
		if index == 0 {
			buttonType = "primary"
		}
		action, err := json.Marshal(taskCardActionBlock{Tag: "action", Actions: []taskCardButton{
			newTaskCardButton(fmt.Sprintf("选择会话 %d", index+1), buttonType, ActionResume, map[string]string{"taskId": option.TaskID}),
		}})
		if err != nil {
			return "", fmt.Errorf("encode resume card action: %w", err)
		}
		card.Elements = append(card.Elements, action)
	}

	encoded, err := json.Marshal(card)
	if err != nil {
		return "", fmt.Errorf("encode resume card: %w", err)
	}
	return string(encoded), nil
}

func buildTaskListCard(view domain.TaskListView) (string, error) {
	if strings.TrimSpace(view.ID) == "" {
		return "", errors.New("task list card ID is required")
	}
	if view.Mode != "active" && view.Mode != "all" {
		return "", errors.New("task list card mode is invalid")
	}
	if view.Page < 1 || view.TotalPages < 1 || view.Page > view.TotalPages {
		return "", errors.New("task list card page is invalid")
	}
	if len(view.Options) == 0 || len(view.Options) > 10 {
		return "", errors.New("task list card must contain 1-10 options")
	}
	card := taskCard{
		Config: taskCardConfig{WideScreenMode: true, UpdateMulti: false},
		Header: taskCardHeader{
			Template: "blue",
			Title:    taskCardText{Tag: "plain_text", Content: "Codex 任务中心"},
		},
	}
	scope := "运行中任务快照"
	if view.Mode == "all" {
		scope = "全部任务快照"
	} else {
		allFinished := true
		for _, option := range view.Options {
			if !isTerminalTaskStatus(option.Status) {
				allFinished = false
				break
			}
		}
		if allFinished {
			scope += "（均已结束）"
		}
	}
	intro, err := json.Marshal(taskCardDiv{
		Tag: "div",
		Text: taskCardText{
			Tag: "lark_md", Content: fmt.Sprintf("**范围**\n%s · 第 %d/%d 页", scope, view.Page, view.TotalPages),
		},
	})
	if err != nil {
		return "", fmt.Errorf("encode task list card scope: %w", err)
	}
	card.Elements = append(card.Elements, intro)

	seen := make(map[string]struct{}, len(view.Options))
	for index, option := range view.Options {
		if strings.TrimSpace(option.TaskID) == "" {
			return "", errors.New("task list card option task ID is required")
		}
		if _, exists := seen[option.TaskID]; exists {
			return "", fmt.Errorf("task list card contains duplicate task ID %q", option.TaskID)
		}
		seen[option.TaskID] = struct{}{}
		if strings.TrimSpace(option.Workspace) == "" {
			return "", errors.New("task list card option workspace is required")
		}
		title := strings.TrimSpace(option.Title)
		if title == "" {
			title = strings.TrimSpace(option.Prompt)
		}
		if title == "" {
			title = "未命名会话"
		}
		status, _ := taskStatusPresentation(option.Status)
		updatedAt := "时间未知"
		if !option.UpdatedAt.IsZero() {
			updatedAt = option.UpdatedAt.Local().Format("2006-01-02 15:04")
		}
		selected := ""
		if option.Selected {
			selected = " · 当前会话"
		}
		detail := fmt.Sprintf(
			"**%d. [%s] %s**\n%s · %s%s",
			index+1,
			status,
			escapeMarkdown(truncateRunes(title, 160)),
			escapeMarkdown(truncateRunes(option.Workspace, 256)),
			updatedAt,
			selected,
		)
		prompt := strings.TrimSpace(option.Prompt)
		if prompt != "" && prompt != title {
			detail += "\n请求：" + escapeMarkdown(truncateRunes(prompt, 300))
		}
		if strings.TrimSpace(option.Summary) != "" {
			label := "进度"
			if isTerminalTaskStatus(option.Status) {
				label = "结果"
			}
			detail += "\n" + label + "：" + truncateLarkMarkdown(formatLarkMarkdown(option.Summary), 300)
		}
		row, err := json.Marshal(taskCardDiv{
			Tag:  "div",
			Text: taskCardText{Tag: "lark_md", Content: detail},
		})
		if err != nil {
			return "", fmt.Errorf("encode task list card option: %w", err)
		}
		card.Elements = append(card.Elements, row)

		buttons := make([]taskCardButton, 0, 3)
		if option.CanSwitch {
			label := "切换会话"
			if option.Selected {
				label = "当前会话"
			}
			buttons = append(buttons, newTaskCardButton(label, "default", ActionTaskSwitch, map[string]string{"taskId": option.TaskID}))
		}
		buttons = append(buttons, newTaskCardButton("查看状态", "default", ActionTaskStatus, map[string]string{"taskId": option.TaskID}))
		if option.CanCancel && !isTerminalTaskStatus(option.Status) {
			buttons = append(buttons, newTaskCardButton("取消任务", "danger", ActionTaskCancel, map[string]string{"taskId": option.TaskID}))
		}
		actions, err := json.Marshal(taskCardActionBlock{Tag: "action", Actions: buttons})
		if err != nil {
			return "", fmt.Errorf("encode task list card actions: %w", err)
		}
		card.Elements = append(card.Elements, actions)
	}

	encoded, err := json.Marshal(card)
	if err != nil {
		return "", fmt.Errorf("encode task list card: %w", err)
	}
	return string(encoded), nil
}

func buildPermissionsCard(view domain.PermissionsView) (string, error) {
	if strings.TrimSpace(view.ID) == "" {
		return "", errors.New("permissions card ID is required")
	}
	currentLabel, ok := permissionModeLabel(view.Current)
	if view.Current == "" {
		currentLabel = "Worker 默认/自定义"
	} else if !ok {
		return "", errors.New("permissions card current mode is invalid")
	}
	card := taskCard{
		Config: taskCardConfig{WideScreenMode: true, UpdateMulti: true},
		Header: taskCardHeader{
			Template: "blue",
			Title:    taskCardText{Tag: "plain_text", Content: "Codex 权限模式"},
		},
	}
	intro, err := json.Marshal(taskCardDiv{
		Tag:  "div",
		Text: taskCardText{Tag: "lark_md", Content: "**当前模式**\n" + currentLabel},
	})
	if err != nil {
		return "", fmt.Errorf("encode permissions card current mode: %w", err)
	}
	card.Elements = append(card.Elements, intro)

	modes := []domain.PermissionMode{
		domain.PermissionManual,
		domain.PermissionAutoReview,
		domain.PermissionUnattended,
	}
	if view.FullAccessAllowed {
		modes = append(modes, domain.PermissionFullAccess)
	}
	buttons := make([]taskCardButton, 0, len(modes))
	for _, mode := range modes {
		label, _ := permissionModeLabel(mode)
		buttonType := "default"
		if mode == view.Current {
			buttonType = "primary"
		}
		buttons = append(buttons, newTaskCardButton(label, buttonType, ActionPermissions, map[string]string{
			"taskId": view.ID,
			"mode":   string(mode),
		}))
	}
	actions, err := json.Marshal(taskCardActionBlock{Tag: "action", Actions: buttons})
	if err != nil {
		return "", fmt.Errorf("encode permissions card actions: %w", err)
	}
	card.Elements = append(card.Elements, actions)
	if view.HasActiveTask {
		notice, err := json.Marshal(taskCardDiv{
			Tag:  "div",
			Text: taskCardText{Tag: "lark_md", Content: "当前运行或排队任务保持原权限，新模式从下一任务生效。"},
		})
		if err != nil {
			return "", fmt.Errorf("encode permissions card active task notice: %w", err)
		}
		card.Elements = append(card.Elements, notice)
	}
	if view.FullAccessAllowed {
		notice, err := json.Marshal(taskCardDiv{
			Tag:  "div",
			Text: taskCardText{Tag: "lark_md", Content: "**风险提示**\nFull Access 可读写整个宿主机，workspace 白名单不再构成文件边界。"},
		})
		if err != nil {
			return "", fmt.Errorf("encode permissions card full access risk: %w", err)
		}
		card.Elements = append(card.Elements, notice)
	} else {
		notice, err := json.Marshal(taskCardDiv{
			Tag:  "div",
			Text: taskCardText{Tag: "lark_md", Content: "Full Access 未获宿主机本地授权，无法从飞书开启。"},
		})
		if err != nil {
			return "", fmt.Errorf("encode permissions card full access notice: %w", err)
		}
		card.Elements = append(card.Elements, notice)
	}

	encoded, err := json.Marshal(card)
	if err != nil {
		return "", fmt.Errorf("encode permissions card: %w", err)
	}
	return string(encoded), nil
}

func permissionModeLabel(mode domain.PermissionMode) (string, bool) {
	switch mode {
	case domain.PermissionManual:
		return "手动审批", true
	case domain.PermissionAutoReview:
		return "自动审查", true
	case domain.PermissionUnattended:
		return "无人值守", true
	case domain.PermissionFullAccess:
		return "Full Access", true
	default:
		return "", false
	}
}

func taskResultLabel(task domain.Task) string {
	if !isTerminalTaskStatus(task.Status) {
		return "进度"
	}
	label := "结果"
	if elapsed, ok := terminalTaskElapsed(task); ok {
		label += "（耗时 " + formatElapsed(elapsed) + "）"
	}
	return label
}

func isTerminalTaskStatus(status domain.TaskStatus) bool {
	switch status {
	case domain.TaskCompleted, domain.TaskFailed, domain.TaskCanceled, domain.TaskInterrupted:
		return true
	default:
		return false
	}
}

func terminalTaskElapsed(task domain.Task) (time.Duration, bool) {
	switch task.Status {
	case domain.TaskCompleted, domain.TaskFailed, domain.TaskCanceled, domain.TaskInterrupted:
	default:
		return 0, false
	}
	if task.CreatedAt.IsZero() || task.UpdatedAt.IsZero() || task.UpdatedAt.Before(task.CreatedAt) {
		return 0, false
	}
	return task.UpdatedAt.Sub(task.CreatedAt), true
}

func formatElapsed(duration time.Duration) string {
	if duration < time.Second {
		return "不到1秒"
	}
	seconds := int64(duration.Round(time.Second) / time.Second)
	hours := seconds / 3600
	minutes := seconds % 3600 / 60
	seconds %= 60

	var result strings.Builder
	if hours > 0 {
		fmt.Fprintf(&result, "%d小时", hours)
	}
	if minutes > 0 {
		fmt.Fprintf(&result, "%d分", minutes)
	}
	if seconds > 0 || result.Len() == 0 {
		fmt.Fprintf(&result, "%d秒", seconds)
	}
	return result.String()
}

func taskCardButtons(view domain.TaskView) []taskCardButton {
	if view.Task.Status == domain.TaskWaitingApproval && view.UserInput != nil {
		buttons := make([]taskCardButton, 0, len(view.UserInput.Options)+1)
		for index, option := range view.UserInput.Options {
			buttonType := "default"
			if index == 0 {
				buttonType = "primary"
			}
			buttons = append(buttons, newTaskCardButton(option.Label, buttonType, ActionChoose, map[string]string{
				"taskId":      view.Task.ID,
				"approvalId":  view.UserInput.ID,
				"questionId":  view.UserInput.QuestionID,
				"optionIndex": fmt.Sprintf("%d", index),
			}))
		}
		buttons = append(buttons, newTaskCardButton("取消任务", "default", ActionCancel, map[string]string{"taskId": view.Task.ID}))
		return buttons
	}
	if view.Task.Status == domain.TaskWaitingApproval && view.Approval != nil {
		base := map[string]string{
			"taskId":     view.Task.ID,
			"approvalId": view.Approval.ID,
		}
		return []taskCardButton{
			newTaskCardButton("批准", "primary", ActionApprove, base),
			newTaskCardButton("拒绝", "danger", ActionReject, base),
		}
	}
	if view.Task.Status == domain.TaskQueued || view.Task.Status == domain.TaskRunning {
		buttons := []taskCardButton{
			newTaskCardButton("查看状态", "default", ActionTaskStatus, map[string]string{"taskId": view.Task.ID}),
		}
		if strings.TrimSpace(view.Task.ThreadID) != "" {
			buttons = append([]taskCardButton{
				newTaskCardButton("切换会话", "default", ActionTaskSwitch, map[string]string{"taskId": view.Task.ID}),
			}, buttons...)
		}
		return append(buttons, newTaskCardButton("取消", "default", ActionCancel, map[string]string{"taskId": view.Task.ID}))
	}
	buttons := make([]taskCardButton, 0, 2)
	if strings.TrimSpace(view.Task.ThreadID) != "" {
		buttons = append(buttons, newTaskCardButton("切换会话", "default", ActionTaskSwitch, map[string]string{"taskId": view.Task.ID}))
	}
	buttons = append(buttons, newTaskCardButton("查看状态", "default", ActionTaskStatus, map[string]string{"taskId": view.Task.ID}))
	return buttons
}

func newTaskCardButton(label, buttonType, action string, values map[string]string) taskCardButton {
	callbackValues := make(map[string]string, len(values)+1)
	for key, value := range values {
		callbackValues[key] = value
	}
	callbackValues["action"] = action
	return taskCardButton{
		Tag:   "button",
		Text:  taskCardText{Tag: "plain_text", Content: label},
		Type:  buttonType,
		Value: callbackValues,
	}
}

func taskStatusPresentation(status domain.TaskStatus) (label, template string) {
	switch status {
	case domain.TaskQueued:
		return "启动中", "blue"
	case domain.TaskRunning:
		return "执行中", "blue"
	case domain.TaskWaitingApproval:
		return "等待审批", "orange"
	case domain.TaskCompleted:
		return "已完成", "green"
	case domain.TaskFailed:
		return "失败", "red"
	case domain.TaskCanceled:
		return "已取消", "grey"
	case domain.TaskInterrupted:
		return "已中断", "grey"
	default:
		return "未知", "grey"
	}
}

func truncateRunes(value string, limit int) string {
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	return string(runes[:limit-1]) + "..."
}

func escapeMarkdown(value string) string {
	value = sanitizeLarkTags(value)
	replacer := strings.NewReplacer(
		"\\", "\\\\",
		"`", "\\`",
		"*", "\\*",
		"_", "\\_",
		"~", "\\~",
		"[", "\\[",
		"]", "\\]",
	)
	return replacer.Replace(value)
}

func formatLarkMarkdown(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	lines := strings.Split(value, "\n")
	formatted := make([]string, 0, len(lines))
	inCodeFence := false

	for index := 0; index < len(lines); {
		trimmed := strings.TrimSpace(lines[index])
		if strings.HasPrefix(trimmed, "```") {
			inCodeFence = !inCodeFence
			formatted = append(formatted, sanitizeLarkTags(trimmed))
			index++
			continue
		}
		if inCodeFence {
			formatted = append(formatted, sanitizeLarkTags(lines[index]))
			index++
			continue
		}

		if index+1 < len(lines) && isMarkdownTableSeparator(lines[index+1]) {
			headers := parseMarkdownTableRow(lines[index])
			rowIndex := index + 2
			rows := make([][]string, 0)
			for rowIndex < len(lines) {
				row := parseMarkdownTableRow(lines[rowIndex])
				if len(row) != len(headers) {
					break
				}
				rows = append(rows, row)
				rowIndex++
			}
			if len(headers) > 1 && len(rows) > 0 {
				formatted = append(formatted, formatMarkdownTable(headers, rows)...)
				index = rowIndex
				continue
			}
		}

		formatted = append(formatted, formatMarkdownLine(lines[index]))
		index++
	}

	return strings.TrimSpace(strings.Join(formatted, "\n"))
}

func formatMarkdownLine(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return ""
	}

	if heading, ok := markdownHeading(trimmed); ok {
		return "**" + sanitizeLarkTags(heading) + "**"
	}
	if isMarkdownRule(trimmed) {
		return "────────"
	}
	if strings.HasPrefix(trimmed, "> ") {
		return "▌ " + sanitizeLarkTags(strings.TrimSpace(trimmed[2:]))
	}
	for _, prefix := range []string{"- ", "* ", "+ "} {
		if strings.HasPrefix(trimmed, prefix) {
			item := strings.TrimSpace(trimmed[len(prefix):])
			item = strings.Replace(item, "[ ] ", "□ ", 1)
			item = strings.Replace(item, "[x] ", "■ ", 1)
			item = strings.Replace(item, "[X] ", "■ ", 1)
			return "• " + sanitizeLarkTags(item)
		}
	}
	return sanitizeLarkTags(trimmed)
}

func markdownHeading(line string) (string, bool) {
	count := 0
	for count < len(line) && line[count] == '#' {
		count++
	}
	if count == 0 || count > 6 || count >= len(line) || line[count] != ' ' {
		return "", false
	}
	return strings.TrimSpace(line[count:]), true
}

func isMarkdownRule(line string) bool {
	if len(line) < 3 {
		return false
	}
	marker := line[0]
	if marker != '-' && marker != '*' && marker != '_' {
		return false
	}
	for _, current := range line {
		if current != rune(marker) && current != ' ' {
			return false
		}
	}
	return true
}

func isMarkdownTableSeparator(line string) bool {
	cells := parseMarkdownTableRow(line)
	if len(cells) < 2 {
		return false
	}
	for _, cell := range cells {
		cell = strings.Trim(strings.TrimSpace(cell), ":")
		if len(cell) < 3 || strings.Trim(cell, "-") != "" {
			return false
		}
	}
	return true
}

func parseMarkdownTableRow(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.Contains(line, "|") {
		return nil
	}
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")

	cells := make([]string, 0)
	var current strings.Builder
	escaped := false
	for _, char := range line {
		if escaped {
			current.WriteRune(char)
			escaped = false
			continue
		}
		if char == '\\' {
			escaped = true
			continue
		}
		if char == '|' {
			cells = append(cells, strings.TrimSpace(current.String()))
			current.Reset()
			continue
		}
		current.WriteRune(char)
	}
	if escaped {
		current.WriteRune('\\')
	}
	cells = append(cells, strings.TrimSpace(current.String()))
	return cells
}

func formatMarkdownTable(headers []string, rows [][]string) []string {
	result := make([]string, 0, len(rows)*(len(headers)+1))
	for rowIndex, row := range rows {
		if rowIndex > 0 {
			result = append(result, "")
		}
		first := sanitizeLarkTags(strings.TrimSpace(row[0]))
		if first != "" {
			result = append(result, "**"+first+"**")
		}
		for column := 1; column < len(headers) && column < len(row); column++ {
			label := sanitizeLarkTags(strings.TrimSpace(headers[column]))
			value := sanitizeLarkTags(strings.TrimSpace(row[column]))
			if label == "" || value == "" {
				continue
			}
			result = append(result, label+"："+value)
		}
	}
	return result
}

func sanitizeLarkTags(value string) string {
	value = strings.ReplaceAll(value, "<", "&lt;")
	return strings.ReplaceAll(value, ">", "&gt;")
}

func truncateLarkMarkdown(value string, limit int) string {
	truncated := truncateRunes(value, limit)
	if strings.Count(truncated, "```")%2 != 0 {
		truncated += "\n```"
	}
	return truncated
}
