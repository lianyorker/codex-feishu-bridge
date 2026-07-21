package bridge

import (
	"context"
	"fmt"
	"strings"

	"github.com/lianyorker/codex-feishu-bridge/internal/codex"
	"github.com/lianyorker/codex-feishu-bridge/internal/config"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

type permissionProfile struct {
	Mode              domain.PermissionMode
	Sandbox           string
	ApprovalPolicy    string
	ApprovalsReviewer string
}

type permissionsMessenger interface {
	SendPermissionsCard(context.Context, string, domain.PermissionsView) (string, error)
	UpdatePermissionsCard(context.Context, string, domain.PermissionsView) error
}

func (s *Service) handlePermissions(ctx context.Context, message Message, arg string) error {
	session := s.session(message.ChatID, message.SenderOpenID)
	fullAccessAllowed := s.fullAccessAllowed(message.ChatType)

	if strings.TrimSpace(arg) != "" {
		mode, ok := parsePermissionMode(arg)
		if !ok {
			return s.reply(ctx, message.MessageID, "用法：/permissions [manual|auto-review|unattended|full-access]")
		}
		if mode == domain.PermissionFullAccess && !fullAccessAllowed {
			return s.reply(ctx, message.MessageID, "Full Access 未获宿主机授权。仅 Host 模式的白名单私聊可用，并且 worker.json 必须设置 codex.allow_full_access=true。")
		}
		if err := s.store.UpdateSession(message.ChatID, message.SenderOpenID, func(current *domain.Session) error {
			current.PermissionMode = mode
			current.UpdatedAt = s.now()
			return nil
		}); err != nil {
			return err
		}
		session.PermissionMode = mode
		session.UpdatedAt = s.now()
		s.logger.Info("permissions changed", "chat_id", message.ChatID, "open_id", message.SenderOpenID, "mode", mode, "source", "command")
	}

	cardID, err := s.newID("permissions")
	if err != nil {
		return fmt.Errorf("create permissions card ID: %w", err)
	}
	view := s.permissionsView(session, cardID, fullAccessAllowed)
	messenger, ok := s.messenger.(permissionsMessenger)
	if !ok {
		return fmt.Errorf("permissions cards are not supported by the configured messenger")
	}
	cardMessageID, err := messenger.SendPermissionsCard(ctx, message.ChatID, view)
	if err != nil {
		return fmt.Errorf("send permissions card: %w", err)
	}
	if err := s.store.UpdateSession(message.ChatID, message.SenderOpenID, func(current *domain.Session) error {
		current.PermissionsCardID = cardID
		current.PermissionsCardMessageID = cardMessageID
		current.PermissionsFullAccessAllowed = fullAccessAllowed
		current.UpdatedAt = s.now()
		return nil
	}); err != nil {
		return err
	}
	return nil
}

func (s *Service) permissionsFromCard(ctx context.Context, action CardAction) (ActionResult, error) {
	mode, ok := parsePermissionMode(string(action.Mode))
	if !ok {
		return failedAction("无效的权限模式"), nil
	}
	session, ok := s.store.GetSession(action.ChatID, action.OperatorOpenID)
	if !ok || session.PermissionsCardID == "" || session.PermissionsCardID != action.TaskID ||
		session.PermissionsCardMessageID == "" || session.PermissionsCardMessageID != action.MessageID {
		return warningAction("权限卡片已失效，请重新使用 /permissions"), nil
	}
	if mode == domain.PermissionFullAccess && (!session.PermissionsFullAccessAllowed || !s.fullAccessConfigured()) {
		return failedAction("Full Access 未获宿主机授权"), nil
	}
	if err := s.store.UpdateSession(action.ChatID, action.OperatorOpenID, func(current *domain.Session) error {
		if current.PermissionsCardID != action.TaskID || current.PermissionsCardMessageID != action.MessageID {
			return fmt.Errorf("permissions card changed")
		}
		current.PermissionMode = mode
		current.UpdatedAt = s.now()
		return nil
	}); err != nil {
		return ActionResult{}, err
	}
	session.PermissionMode = mode
	view := s.permissionsView(session, session.PermissionsCardID, session.PermissionsFullAccessAllowed && s.fullAccessConfigured())
	messenger, ok := s.messenger.(permissionsMessenger)
	if !ok {
		return ActionResult{}, fmt.Errorf("permissions cards are not supported by the configured messenger")
	}
	if err := messenger.UpdatePermissionsCard(ctx, action.MessageID, view); err != nil {
		return ActionResult{}, fmt.Errorf("update permissions card: %w", err)
	}
	s.logger.Info("permissions changed", "chat_id", action.ChatID, "open_id", action.OperatorOpenID, "mode", mode, "source", "card")
	message := "已切换为" + permissionModeText(mode)
	if view.HasActiveTask {
		message += "；当前任务保持原权限，新模式从下一任务生效"
	}
	return successfulAction(message), nil
}

func (s *Service) permissionsView(session domain.Session, cardID string, fullAccessAllowed bool) domain.PermissionsView {
	return domain.PermissionsView{
		ID:                cardID,
		Current:           s.currentPermissionMode(session),
		FullAccessAllowed: fullAccessAllowed,
		HasActiveTask:     s.hasActivePermissionTask(session.ChatID, session.RequesterOpenID),
	}
}

func (s *Service) hasActivePermissionTask(chatID, requesterOpenID string) bool {
	for _, task := range s.store.ListTasks() {
		if task.ChatID == chatID && task.RequesterOpenID == requesterOpenID && !isTerminal(task.Status) {
			return true
		}
	}
	return false
}

func (s *Service) currentPermissionMode(session domain.Session) domain.PermissionMode {
	if session.PermissionMode == domain.PermissionFullAccess && !s.fullAccessConfigured() {
		return permissionModeForProfile(s.defaultPermissionProfile())
	}
	if _, ok := permissionProfileForMode(session.PermissionMode); ok {
		return session.PermissionMode
	}
	return permissionModeForProfile(s.defaultPermissionProfile())
}

func (s *Service) snapshotPermissions(session domain.Session) permissionProfile {
	if session.PermissionMode == domain.PermissionFullAccess && !s.fullAccessConfigured() {
		return s.defaultPermissionProfile()
	}
	if profile, ok := permissionProfileForMode(session.PermissionMode); ok {
		return profile
	}
	return s.defaultPermissionProfile()
}

func (s *Service) taskPermissions(task domain.Task) permissionProfile {
	if strings.TrimSpace(task.Sandbox) != "" && strings.TrimSpace(task.ApprovalPolicy) != "" && strings.TrimSpace(task.ApprovalsReviewer) != "" {
		return permissionProfile{
			Mode:              task.PermissionMode,
			Sandbox:           task.Sandbox,
			ApprovalPolicy:    task.ApprovalPolicy,
			ApprovalsReviewer: task.ApprovalsReviewer,
		}
	}
	return s.defaultPermissionProfile()
}

func (s *Service) defaultPermissionProfile() permissionProfile {
	profile := permissionProfile{
		Sandbox:           s.cfg.Codex.Sandbox,
		ApprovalPolicy:    s.cfg.Codex.ApprovalPolicy,
		ApprovalsReviewer: s.cfg.Codex.ApprovalsReviewer,
	}
	profile.Mode = permissionModeForProfile(profile)
	return profile
}

func permissionProfileForMode(mode domain.PermissionMode) (permissionProfile, bool) {
	switch mode {
	case domain.PermissionManual:
		return permissionProfile{Mode: mode, Sandbox: "workspace-write", ApprovalPolicy: "on-request", ApprovalsReviewer: "user"}, true
	case domain.PermissionAutoReview:
		return permissionProfile{Mode: mode, Sandbox: "workspace-write", ApprovalPolicy: "on-request", ApprovalsReviewer: "auto_review"}, true
	case domain.PermissionUnattended:
		return permissionProfile{Mode: mode, Sandbox: "workspace-write", ApprovalPolicy: "never", ApprovalsReviewer: "user"}, true
	case domain.PermissionFullAccess:
		return permissionProfile{Mode: mode, Sandbox: "danger-full-access", ApprovalPolicy: "never", ApprovalsReviewer: "user"}, true
	default:
		return permissionProfile{}, false
	}
}

func permissionModeForProfile(profile permissionProfile) domain.PermissionMode {
	for _, mode := range []domain.PermissionMode{
		domain.PermissionManual,
		domain.PermissionAutoReview,
		domain.PermissionUnattended,
		domain.PermissionFullAccess,
	} {
		candidate, _ := permissionProfileForMode(mode)
		if profile.Sandbox == candidate.Sandbox && profile.ApprovalPolicy == candidate.ApprovalPolicy && profile.ApprovalsReviewer == candidate.ApprovalsReviewer {
			return mode
		}
	}
	return ""
}

func parsePermissionMode(value string) (domain.PermissionMode, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "manual", "ask", "on-request":
		return domain.PermissionManual, true
	case "auto", "auto-review", "auto_review":
		return domain.PermissionAutoReview, true
	case "unattended", "never":
		return domain.PermissionUnattended, true
	case "full", "full-access", "danger-full-access":
		return domain.PermissionFullAccess, true
	default:
		return "", false
	}
}

func permissionModeText(mode domain.PermissionMode) string {
	switch mode {
	case domain.PermissionManual:
		return "人工审批"
	case domain.PermissionAutoReview:
		return "自动审查"
	case domain.PermissionUnattended:
		return "无人值守"
	case domain.PermissionFullAccess:
		return "Full Access"
	default:
		return "Worker 默认/自定义"
	}
}

func taskPermissionText(task domain.Task) string {
	label := permissionModeText(task.PermissionMode)
	if task.Sandbox == "" || task.ApprovalPolicy == "" || task.ApprovalsReviewer == "" {
		return label
	}
	return fmt.Sprintf("%s（%s / %s / %s）", label, task.Sandbox, task.ApprovalPolicy, task.ApprovalsReviewer)
}

func (s *Service) fullAccessAllowed(chatType string) bool {
	privateChat := chatType == "p2p" || chatType == "single"
	return privateChat && s.fullAccessConfigured()
}

func (s *Service) fullAccessConfigured() bool {
	return s.cfg.Codex.Mode == config.CodexModeHost && s.cfg.Codex.AllowFullAccess
}

func sandboxPolicyForProfile(profile permissionProfile) any {
	switch profile.Sandbox {
	case "read-only":
		return codex.ReadOnlySandboxPolicy()
	case "danger-full-access":
		return codex.DangerFullAccessSandboxPolicy()
	default:
		return codex.WorkspaceWriteSandboxPolicy()
	}
}
