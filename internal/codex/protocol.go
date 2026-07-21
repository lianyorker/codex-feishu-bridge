package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrClosed           = errors.New("codex app-server client is closed")
	ErrAlreadyResponded = errors.New("codex app-server request was already answered")
)

// RPCError is an error returned by codex app-server for a JSON-RPC request.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("codex app-server error %d: %s", e.Code, e.Message)
}

type ClientInfo struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
}

type Capabilities struct {
	ExperimentalAPI           bool     `json:"experimentalApi,omitempty"`
	OptOutNotificationMethods []string `json:"optOutNotificationMethods,omitempty"`
}

type InitializeParams struct {
	ClientInfo   ClientInfo    `json:"clientInfo"`
	Capabilities *Capabilities `json:"capabilities,omitempty"`
}

type InitializeResult struct {
	UserAgent      string `json:"userAgent"`
	CodexHome      string `json:"codexHome"`
	PlatformFamily string `json:"platformFamily"`
	PlatformOS     string `json:"platformOs"`
}

type ApprovalsReviewer string

const (
	ApprovalsReviewerUser       ApprovalsReviewer = "user"
	ApprovalsReviewerAutoReview ApprovalsReviewer = "auto_review"
)

type ThreadStartParams struct {
	CWD                   string            `json:"cwd,omitempty"`
	Model                 string            `json:"model,omitempty"`
	ApprovalPolicy        string            `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer     ApprovalsReviewer `json:"approvalsReviewer,omitempty"`
	RuntimeWorkspaceRoots []string          `json:"runtimeWorkspaceRoots,omitempty"`
	Sandbox               string            `json:"sandbox,omitempty"`
	BaseInstructions      string            `json:"baseInstructions,omitempty"`
	Ephemeral             bool              `json:"ephemeral,omitempty"`
}

type ThreadResumeParams struct {
	ThreadID              string            `json:"threadId"`
	CWD                   string            `json:"cwd,omitempty"`
	Model                 string            `json:"model,omitempty"`
	ApprovalPolicy        string            `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer     ApprovalsReviewer `json:"approvalsReviewer,omitempty"`
	RuntimeWorkspaceRoots []string          `json:"runtimeWorkspaceRoots,omitempty"`
	Sandbox               string            `json:"sandbox,omitempty"`
}

type ThreadForkParams struct {
	ThreadID              string            `json:"threadId"`
	LastTurnID            string            `json:"lastTurnId,omitempty"`
	CWD                   string            `json:"cwd,omitempty"`
	Model                 string            `json:"model,omitempty"`
	RuntimeWorkspaceRoots []string          `json:"runtimeWorkspaceRoots,omitempty"`
	ApprovalPolicy        string            `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer     ApprovalsReviewer `json:"approvalsReviewer,omitempty"`
	Sandbox               string            `json:"sandbox,omitempty"`
	Ephemeral             bool              `json:"ephemeral,omitempty"`
}

type ThreadListParams struct {
	Archived       *bool    `json:"archived,omitempty"`
	Cursor         string   `json:"cursor,omitempty"`
	CWD            []string `json:"cwd,omitempty"`
	Limit          int      `json:"limit,omitempty"`
	SearchTerm     string   `json:"searchTerm,omitempty"`
	SortDirection  string   `json:"sortDirection,omitempty"`
	SortKey        string   `json:"sortKey,omitempty"`
	SourceKinds    []string `json:"sourceKinds,omitempty"`
	UseStateDBOnly bool     `json:"useStateDbOnly,omitempty"`
}

type ThreadReadParams struct {
	ThreadID     string `json:"threadId"`
	IncludeTurns bool   `json:"includeTurns,omitempty"`
}

type ThreadUnsubscribeParams struct {
	ThreadID string `json:"threadId"`
}

type ThreadUnsubscribeResult struct {
	Status string `json:"status"`
}

type Input struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	Name string `json:"name,omitempty"`
	Path string `json:"path,omitempty"`
	URL  string `json:"url,omitempty"`
}

func TextInput(text string) Input {
	return Input{Type: "text", Text: text}
}

func LocalImageInput(path string) Input {
	return Input{Type: "localImage", Path: path}
}

func ReadOnlySandboxPolicy() map[string]any {
	return map[string]any{"type": "readOnly"}
}

func WorkspaceWriteSandboxPolicy() map[string]any {
	return map[string]any{"type": "workspaceWrite"}
}

func DangerFullAccessSandboxPolicy() map[string]any {
	return map[string]any{"type": "dangerFullAccess"}
}

type TurnStartParams struct {
	ThreadID              string            `json:"threadId"`
	Input                 []Input           `json:"input"`
	Model                 string            `json:"model,omitempty"`
	ApprovalPolicy        string            `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer     ApprovalsReviewer `json:"approvalsReviewer,omitempty"`
	RuntimeWorkspaceRoots []string          `json:"runtimeWorkspaceRoots,omitempty"`
	SandboxPolicy         any               `json:"sandboxPolicy,omitempty"`
	ReasoningEffort       string            `json:"effort,omitempty"`
}

type TurnInterruptParams struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
}

type ThreadStatus struct {
	Type        string   `json:"type"`
	ActiveFlags []string `json:"activeFlags,omitempty"`
}

type ThreadTurnError struct {
	Message string `json:"message"`
}

type ThreadTurn struct {
	ID          string            `json:"id"`
	Status      string            `json:"status"`
	StartedAt   *int64            `json:"startedAt,omitempty"`
	CompletedAt *int64            `json:"completedAt,omitempty"`
	DurationMS  *int64            `json:"durationMs,omitempty"`
	Error       *ThreadTurnError  `json:"error,omitempty"`
	Items       []json.RawMessage `json:"items"`
	ItemsView   string            `json:"itemsView,omitempty"`
}

// Thread retains the fields used by the bridge and the complete app-server
// response so callers remain compatible with additional Codex fields.
type Thread struct {
	ID            string          `json:"id"`
	SessionID     string          `json:"sessionId,omitempty"`
	ForkedFromID  string          `json:"forkedFromId,omitempty"`
	Preview       string          `json:"preview,omitempty"`
	Name          string          `json:"name,omitempty"`
	CWD           string          `json:"cwd,omitempty"`
	CLI           string          `json:"cliVersion,omitempty"`
	ModelProvider string          `json:"modelProvider,omitempty"`
	CreatedAt     int64           `json:"createdAt,omitempty"`
	UpdatedAt     int64           `json:"updatedAt,omitempty"`
	RecencyAt     *int64          `json:"recencyAt,omitempty"`
	Ephemeral     bool            `json:"ephemeral,omitempty"`
	Source        json.RawMessage `json:"source,omitempty"`
	Status        ThreadStatus    `json:"status,omitempty"`
	Turns         []ThreadTurn    `json:"turns,omitempty"`
	Raw           json.RawMessage `json:"-"`
}

type ThreadListResult struct {
	Data            []Thread `json:"data"`
	NextCursor      *string  `json:"nextCursor"`
	BackwardsCursor *string  `json:"backwardsCursor"`
}

type Turn struct {
	ID  string
	Raw json.RawMessage
}

type EventKind string

const (
	EventNotification  EventKind = "notification"
	EventServerRequest EventKind = "server_request"
	EventProcessExit   EventKind = "process_exit"
)

type Event struct {
	Kind    EventKind
	Method  string
	Params  json.RawMessage
	Request *ServerRequest
	Err     error
}

type ApprovalKind string

const (
	ApprovalNone    ApprovalKind = ""
	ApprovalCommand ApprovalKind = "command"
	ApprovalFile    ApprovalKind = "file"
)

const (
	MethodCommandApproval       = "item/commandExecution/requestApproval"
	MethodFileApproval          = "item/fileChange/requestApproval"
	MethodPermissionsApproval   = "item/permissions/requestApproval"
	MethodRequestUserInput      = "item/tool/requestUserInput"
	MethodMCPElicitation        = "mcpServer/elicitation/request"
	MethodDynamicToolCall       = "item/tool/call"
	MethodServerRequestResolved = "serverRequest/resolved"
	MethodLegacyCommandApproval = "execCommandApproval"
	MethodLegacyFileApproval    = "applyPatchApproval"
)

type UserInputAnswer struct {
	Answers []string `json:"answers"`
}

type UserInputResponse struct {
	Answers map[string]UserInputAnswer `json:"answers"`
}

type PermissionsApprovalResponse struct {
	Permissions map[string]any `json:"permissions"`
	Scope       string         `json:"scope"`
}

type ApprovalDecision string

const (
	DecisionAccept ApprovalDecision = "accept"
	// DecisionAcceptForSession is retained for decoding compatibility. Bridge
	// responses reject it so an approval can never become session-scoped.
	DecisionAcceptForSession ApprovalDecision = "acceptForSession"
	DecisionDecline          ApprovalDecision = "decline"
	DecisionCancel           ApprovalDecision = "cancel"
)

func (r *ServerRequest) SupportsApprovalDecision(decision ApprovalDecision) (bool, error) {
	if r == nil {
		return false, ErrClosed
	}
	if decision == DecisionAcceptForSession {
		return false, nil
	}
	if _, err := approvalResponseDecision(r.Method, decision); err != nil {
		return false, err
	}
	available, constrained, err := r.availableApprovalDecisions()
	if err != nil {
		return false, err
	}
	if !constrained {
		return true, nil
	}
	return available[decision], nil
}

func (r *ServerRequest) effectiveApprovalDecision(decision ApprovalDecision) (ApprovalDecision, error) {
	if decision == DecisionAcceptForSession {
		return "", fmt.Errorf("session-scoped approval decisions are not allowed")
	}
	if _, err := approvalResponseDecision(r.Method, decision); err != nil {
		return "", err
	}
	available, constrained, err := r.availableApprovalDecisions()
	if err != nil {
		return "", err
	}
	if !constrained || available[decision] {
		return decision, nil
	}
	for _, fallback := range []ApprovalDecision{DecisionDecline, DecisionCancel} {
		if available[fallback] {
			return fallback, nil
		}
	}
	return "", fmt.Errorf("codex did not offer a safe one-shot approval decision")
}

func (r *ServerRequest) availableApprovalDecisions() (map[ApprovalDecision]bool, bool, error) {
	if r == nil || r.Method != MethodCommandApproval {
		return nil, false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(r.Params, &fields); err != nil {
		return nil, false, fmt.Errorf("decode approval parameters: %w", err)
	}
	raw, ok := fields["availableDecisions"]
	if !ok || strings.TrimSpace(string(raw)) == "null" {
		return nil, false, nil
	}
	var decisions []json.RawMessage
	if err := json.Unmarshal(raw, &decisions); err != nil {
		return nil, true, fmt.Errorf("decode available approval decisions: %w", err)
	}
	available := make(map[ApprovalDecision]bool)
	for _, rawDecision := range decisions {
		var value ApprovalDecision
		if json.Unmarshal(rawDecision, &value) != nil {
			continue
		}
		switch value {
		case DecisionAccept, DecisionDecline, DecisionCancel:
			available[value] = true
		}
	}
	return available, true, nil
}

// ApprovalKind classifies both current v2 and older approval method names.
func (r *ServerRequest) ApprovalKind() ApprovalKind {
	if r == nil {
		return ApprovalNone
	}
	switch r.Method {
	case MethodCommandApproval, MethodLegacyCommandApproval:
		return ApprovalCommand
	case MethodFileApproval, MethodLegacyFileApproval:
		return ApprovalFile
	}
	method := strings.ToLower(r.Method)
	if !strings.Contains(method, "approval") {
		return ApprovalNone
	}
	if strings.Contains(method, "command") || strings.Contains(method, "exec") {
		return ApprovalCommand
	}
	if strings.Contains(method, "file") || strings.Contains(method, "patch") {
		return ApprovalFile
	}
	return ApprovalNone
}

func approvalResponseDecision(method string, decision ApprovalDecision) (string, error) {
	switch decision {
	case DecisionAccept, DecisionDecline, DecisionCancel:
	default:
		return "", fmt.Errorf("unsupported approval decision %q", decision)
	}

	switch method {
	case MethodCommandApproval, MethodFileApproval:
		return string(decision), nil
	case MethodLegacyCommandApproval, MethodLegacyFileApproval:
		switch decision {
		case DecisionAccept:
			return "approved", nil
		case DecisionDecline:
			return "denied", nil
		case DecisionCancel:
			return "abort", nil
		}
	default:
		return "", fmt.Errorf("method %q is not a supported approval request", method)
	}
	return "", fmt.Errorf("unsupported approval decision %q", decision)
}
