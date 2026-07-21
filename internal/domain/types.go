package domain

import "time"

type TaskStatus string

const (
	TaskQueued          TaskStatus = "queued"
	TaskRunning         TaskStatus = "running"
	TaskWaitingApproval TaskStatus = "waiting_approval"
	TaskCompleted       TaskStatus = "completed"
	TaskFailed          TaskStatus = "failed"
	TaskCanceled        TaskStatus = "canceled"
	TaskInterrupted     TaskStatus = "interrupted"
)

type Task struct {
	ID                string         `json:"id"`
	ChatID            string         `json:"chat_id"`
	RequesterOpenID   string         `json:"requester_open_id"`
	ChatType          string         `json:"chat_type,omitempty"`
	Workspace         string         `json:"workspace"`
	Prompt            string         `json:"prompt"`
	ThreadID          string         `json:"thread_id,omitempty"`
	TurnID            string         `json:"turn_id,omitempty"`
	PermissionMode    PermissionMode `json:"permission_mode,omitempty"`
	Sandbox           string         `json:"sandbox,omitempty"`
	ApprovalPolicy    string         `json:"approval_policy,omitempty"`
	ApprovalsReviewer string         `json:"approvals_reviewer,omitempty"`
	CardMessageID     string         `json:"card_message_id,omitempty"`
	Status            TaskStatus     `json:"status"`
	Summary           string         `json:"summary,omitempty"`
	Error             string         `json:"error,omitempty"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
}

type ThreadControlState string

const (
	ThreadControlManaged  ThreadControlState = "managed"
	ThreadControlReleased ThreadControlState = "released"
)

type Session struct {
	ChatID          string                        `json:"chat_id"`
	RequesterOpenID string                        `json:"requester_open_id"`
	Workspace       string                        `json:"workspace"`
	ThreadID        string                        `json:"thread_id,omitempty"`
	ThreadControls  map[string]ThreadControlState `json:"thread_controls,omitempty"`
	// ActiveTaskID is the active task on the selected thread, not every task owned by the session.
	ActiveTaskID                 string         `json:"active_task_id,omitempty"`
	WatchEnabled                 bool           `json:"watch_enabled,omitempty"`
	PermissionMode               PermissionMode `json:"permission_mode,omitempty"`
	PermissionsCardID            string         `json:"permissions_card_id,omitempty"`
	PermissionsCardMessageID     string         `json:"permissions_card_message_id,omitempty"`
	PermissionsFullAccessAllowed bool           `json:"permissions_full_access_allowed,omitempty"`
	UpdatedAt                    time.Time      `json:"updated_at"`
}

type ApprovalKind string

const MaxApprovalDetailRunes = 1800

const (
	ApprovalCommand ApprovalKind = "command"
	ApprovalFile    ApprovalKind = "file"
	ApprovalOther   ApprovalKind = "other"
)

type Approval struct {
	ID              string       `json:"id"`
	TaskID          string       `json:"task_id"`
	RequesterOpenID string       `json:"requester_open_id"`
	Kind            ApprovalKind `json:"kind"`
	Title           string       `json:"title"`
	Detail          string       `json:"detail"`
	ExpiresAt       time.Time    `json:"expires_at"`
}

type UserInputOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

type UserInputPrompt struct {
	ID              string            `json:"id"`
	TaskID          string            `json:"task_id"`
	RequesterOpenID string            `json:"requester_open_id"`
	QuestionID      string            `json:"question_id"`
	Header          string            `json:"header"`
	Question        string            `json:"question"`
	QuestionNumber  int               `json:"question_number"`
	QuestionCount   int               `json:"question_count"`
	Options         []UserInputOption `json:"options"`
	ExpiresAt       time.Time         `json:"expires_at"`
}

type TaskView struct {
	Task      Task             `json:"task"`
	Approval  *Approval        `json:"approval,omitempty"`
	UserInput *UserInputPrompt `json:"user_input,omitempty"`
}

type ResumeOption struct {
	TaskID    string     `json:"task_id"`
	Prompt    string     `json:"prompt"`
	Summary   string     `json:"summary,omitempty"`
	Status    TaskStatus `json:"status"`
	UpdatedAt time.Time  `json:"updated_at"`
}

type ResumeView struct {
	ID        string         `json:"id"`
	Workspace string         `json:"workspace"`
	Options   []ResumeOption `json:"options"`
}

type TaskListOption struct {
	TaskID    string     `json:"task_id"`
	Title     string     `json:"title"`
	Prompt    string     `json:"prompt"`
	Summary   string     `json:"summary,omitempty"`
	Workspace string     `json:"workspace"`
	Status    TaskStatus `json:"status"`
	UpdatedAt time.Time  `json:"updated_at"`
	Selected  bool       `json:"selected,omitempty"`
	CanSwitch bool       `json:"can_switch,omitempty"`
	CanCancel bool       `json:"can_cancel,omitempty"`
}

type TaskListView struct {
	ID         string           `json:"id"`
	Mode       string           `json:"mode"`
	Page       int              `json:"page"`
	TotalPages int              `json:"total_pages"`
	Options    []TaskListOption `json:"options"`
}
