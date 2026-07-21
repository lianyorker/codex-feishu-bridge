package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	defaultTaskTimeout     = 30 * time.Minute
	defaultApprovalTimeout = 5 * time.Minute
	CodexModeIsolated      = "isolated"
	CodexModeHost          = "host"
)

type Config struct {
	Feishu             FeishuConfig
	Codex              CodexConfig       `json:"codex"`
	DefaultWorkspace   string            `json:"default_workspace"`
	Workspaces         map[string]string `json:"workspaces"`
	AllowedOpenIDs     []string          `json:"allowed_open_ids"`
	AllowedChatIDs     []string          `json:"allowed_chat_ids"`
	AllowGroupChats    bool              `json:"allow_group_chats"`
	DataDir            string            `json:"data_dir"`
	TaskTimeout        time.Duration     `json:"-"`
	ApprovalTimeout    time.Duration     `json:"-"`
	MaxConcurrentTasks int               `json:"max_concurrent_tasks"`
	allowedOpenIDs     map[string]struct{}
	allowedChatIDs     map[string]struct{}
}

type FeishuConfig struct {
	AppID     string
	AppSecret string
}

type CodexConfig struct {
	Mode              string `json:"mode"`
	Bin               string `json:"bin"`
	Home              string `json:"home"`
	Model             string `json:"model"`
	ReasoningEffort   string `json:"reasoning_effort"`
	Sandbox           string `json:"sandbox"`
	AllowFullAccess   bool   `json:"allow_full_access"`
	ApprovalPolicy    string `json:"approval_policy"`
	ApprovalsReviewer string `json:"approvals_reviewer"`
	AutoApprove       bool   `json:"auto_approve"`
}

type fileConfig struct {
	Codex              CodexConfig       `json:"codex"`
	DefaultWorkspace   string            `json:"default_workspace"`
	Workspaces         map[string]string `json:"workspaces"`
	AllowedOpenIDs     []string          `json:"allowed_open_ids"`
	AllowedChatIDs     []string          `json:"allowed_chat_ids"`
	AllowGroupChats    bool              `json:"allow_group_chats"`
	DataDir            string            `json:"data_dir"`
	TaskTimeout        string            `json:"task_timeout"`
	ApprovalTimeout    string            `json:"approval_timeout"`
	MaxConcurrentTasks int               `json:"max_concurrent_tasks"`
}

func Load(path string) (Config, error) {
	return load(path, true)
}

func LoadWorker(path string) (Config, error) {
	return load(path, false)
}

func load(path string, requireFeishu bool) (Config, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return Config{}, fmt.Errorf("resolve config path: %w", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}

	var raw fileConfig
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&raw); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return Config{}, errors.New("decode config: multiple JSON values are not allowed")
		}
		return Config{}, fmt.Errorf("decode config: %w", err)
	}

	taskTimeout, err := parseDuration(raw.TaskTimeout, defaultTaskTimeout, "task_timeout")
	if err != nil {
		return Config{}, err
	}
	approvalTimeout, err := parseDuration(raw.ApprovalTimeout, defaultApprovalTimeout, "approval_timeout")
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		Codex:              raw.Codex,
		DefaultWorkspace:   strings.TrimSpace(raw.DefaultWorkspace),
		Workspaces:         raw.Workspaces,
		AllowedOpenIDs:     normalizeList(raw.AllowedOpenIDs),
		AllowedChatIDs:     normalizeList(raw.AllowedChatIDs),
		AllowGroupChats:    raw.AllowGroupChats,
		DataDir:            raw.DataDir,
		TaskTimeout:        taskTimeout,
		ApprovalTimeout:    approvalTimeout,
		MaxConcurrentTasks: raw.MaxConcurrentTasks,
	}
	if requireFeishu {
		cfg.Feishu = FeishuConfig{
			AppID:     strings.TrimSpace(os.Getenv("FEISHU_APP_ID")),
			AppSecret: strings.TrimSpace(os.Getenv("FEISHU_APP_SECRET")),
		}
	}
	if cfg.Codex.Bin == "" {
		cfg.Codex.Bin = defaultCodexBin()
	}
	cfg.Codex.Mode = strings.TrimSpace(cfg.Codex.Mode)
	if cfg.Codex.Mode == "" {
		cfg.Codex.Mode = CodexModeIsolated
	}
	if cfg.Codex.Sandbox == "" {
		cfg.Codex.Sandbox = "workspace-write"
	}
	if strings.TrimSpace(cfg.Codex.ReasoningEffort) == "" {
		cfg.Codex.ReasoningEffort = "medium"
	} else {
		cfg.Codex.ReasoningEffort = strings.TrimSpace(cfg.Codex.ReasoningEffort)
	}
	if cfg.Codex.ApprovalPolicy == "" {
		cfg.Codex.ApprovalPolicy = "on-request"
	}
	cfg.Codex.ApprovalsReviewer = strings.TrimSpace(cfg.Codex.ApprovalsReviewer)
	if cfg.Codex.ApprovalsReviewer == "" {
		cfg.Codex.ApprovalsReviewer = "user"
	}
	if cfg.MaxConcurrentTasks == 0 {
		cfg.MaxConcurrentTasks = 1
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "data"
	}
	if !filepath.IsAbs(cfg.DataDir) {
		cfg.DataDir = filepath.Join(filepath.Dir(path), cfg.DataDir)
	}
	cfg.DataDir = filepath.Clean(cfg.DataDir)
	switch cfg.Codex.Mode {
	case CodexModeIsolated:
		if strings.TrimSpace(cfg.Codex.Home) == "" {
			cfg.Codex.Home = filepath.Join(cfg.DataDir, "codex-home")
		} else if !filepath.IsAbs(cfg.Codex.Home) {
			cfg.Codex.Home = filepath.Join(filepath.Dir(path), cfg.Codex.Home)
		}
	case CodexModeHost:
		if strings.TrimSpace(cfg.Codex.Home) != "" {
			return Config{}, errors.New("codex.home must not be set when codex.mode is host")
		}
		cfg.Codex.Home = strings.TrimSpace(os.Getenv("CODEX_HOME"))
		if cfg.Codex.Home == "" {
			userHome, err := os.UserHomeDir()
			if err != nil {
				return Config{}, fmt.Errorf("resolve current user home for host Codex mode: %w", err)
			}
			cfg.Codex.Home = filepath.Join(userHome, ".codex")
		}
	default:
		return Config{}, errors.New("codex.mode must be isolated or host")
	}
	cfg.Codex.Home = filepath.Clean(cfg.Codex.Home)

	if err := cfg.validate(path, requireFeishu); err != nil {
		return Config{}, err
	}
	cfg.allowedOpenIDs = toSet(cfg.AllowedOpenIDs)
	cfg.allowedChatIDs = toSet(cfg.AllowedChatIDs)
	return cfg, nil
}

func defaultCodexBin() string {
	if runtime.GOOS == "windows" {
		return "codex.cmd"
	}
	return "codex"
}

func (c Config) Workspace(alias string) (string, bool) {
	path, ok := c.Workspaces[alias]
	return path, ok
}

func (c Config) IsUserAllowed(openID string) bool {
	_, ok := c.allowedOpenIDs[openID]
	return ok
}

func (c Config) IsChatAllowed(chatID string) bool {
	if len(c.allowedChatIDs) == 0 {
		return true
	}
	_, ok := c.allowedChatIDs[chatID]
	return ok
}

func (c *Config) validate(configPath string, requireFeishu bool) error {
	if requireFeishu {
		if c.Feishu.AppID == "" {
			return errors.New("FEISHU_APP_ID is required")
		}
		if c.Feishu.AppSecret == "" {
			return errors.New("FEISHU_APP_SECRET is required")
		}
	}
	if len(c.AllowedOpenIDs) == 0 {
		return errors.New("allowed_open_ids must contain at least one user")
	}
	if len(c.Workspaces) == 0 {
		return errors.New("workspaces must contain at least one entry")
	}
	if _, ok := c.Workspaces[c.DefaultWorkspace]; !ok {
		return fmt.Errorf("default_workspace %q is not defined", c.DefaultWorkspace)
	}
	for alias, path := range c.Workspaces {
		if strings.TrimSpace(alias) == "" {
			return errors.New("workspace alias cannot be empty")
		}
		if !filepath.IsAbs(path) {
			return fmt.Errorf("workspace %q must use an absolute path", alias)
		}
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("workspace %q: %w", alias, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("workspace %q is not a directory", alias)
		}
		resolved, err := canonicalPath(path)
		if err != nil {
			return fmt.Errorf("resolve workspace %q: %w", alias, err)
		}
		c.Workspaces[alias] = resolved
	}
	resolvedConfig, err := canonicalPath(configPath)
	if err != nil {
		return fmt.Errorf("resolve config path: %w", err)
	}
	resolvedDataDir, err := canonicalPath(c.DataDir)
	if err != nil {
		return fmt.Errorf("resolve data directory: %w", err)
	}
	c.DataDir = resolvedDataDir
	if err := validateDataDirIsolation(resolvedDataDir); err != nil {
		return err
	}
	resolvedCodexHome, err := canonicalPath(c.Codex.Home)
	if err != nil {
		return fmt.Errorf("resolve codex home: %w", err)
	}
	c.Codex.Home = resolvedCodexHome
	if c.Codex.Mode == CodexModeIsolated {
		if err := validateCodexHomeIsolation(resolvedCodexHome); err != nil {
			return err
		}
	}
	if pathInside(resolvedDataDir, resolvedConfig) {
		return errors.New("data_dir must not contain the config file")
	}
	for alias, workspace := range c.Workspaces {
		if pathInside(workspace, resolvedConfig) {
			return fmt.Errorf("config file must be outside workspace %q", alias)
		}
		if pathsOverlap(workspace, resolvedDataDir) {
			if pathInside(workspace, resolvedDataDir) {
				return fmt.Errorf("data_dir must be outside workspace %q", alias)
			}
			return fmt.Errorf("data_dir must not contain workspace %q", alias)
		}
		if c.Codex.Mode == CodexModeIsolated && pathsOverlap(workspace, resolvedCodexHome) {
			if pathInside(workspace, resolvedCodexHome) {
				return fmt.Errorf("codex.home must be outside workspace %q", alias)
			}
			return fmt.Errorf("codex.home must not contain workspace %q", alias)
		}
	}
	if c.TaskTimeout < time.Minute || c.TaskTimeout > 24*time.Hour {
		return errors.New("task_timeout must be between 1m and 24h")
	}
	if c.ApprovalTimeout < 30*time.Second || c.ApprovalTimeout > time.Hour {
		return errors.New("approval_timeout must be between 30s and 1h")
	}
	if c.MaxConcurrentTasks < 1 || c.MaxConcurrentTasks > 8 {
		return errors.New("max_concurrent_tasks must be between 1 and 8")
	}
	if c.AllowGroupChats && len(c.AllowedChatIDs) == 0 {
		return errors.New("allowed_chat_ids is required when allow_group_chats is true")
	}
	if c.Codex.AllowFullAccess && c.Codex.Mode != CodexModeHost {
		return errors.New("codex.allow_full_access=true requires codex.mode=host")
	}
	switch c.Codex.Sandbox {
	case "read-only", "workspace-write":
	case "danger-full-access":
		if c.Codex.Mode != CodexModeHost {
			return errors.New("codex.sandbox danger-full-access requires codex.mode=host")
		}
		if !c.Codex.AllowFullAccess {
			return errors.New("codex.sandbox danger-full-access requires codex.allow_full_access=true")
		}
	default:
		return errors.New("codex.sandbox must be read-only, workspace-write, or danger-full-access")
	}
	switch c.Codex.ApprovalPolicy {
	case "untrusted", "on-request", "never":
	default:
		return errors.New("codex.approval_policy must be untrusted, on-request, or never")
	}
	switch c.Codex.ApprovalsReviewer {
	case "user", "auto_review":
	default:
		return errors.New("codex.approvals_reviewer must be user or auto_review")
	}
	if c.Codex.AutoApprove {
		return errors.New("codex.auto_approve=true is no longer supported; use codex.approvals_reviewer=auto_review or codex.approval_policy=never")
	}
	return nil
}

func validateDataDirIsolation(dataDir string) error {
	volumeRoot := filesystemVolumeRoot(dataDir)
	if pathsEqual(dataDir, volumeRoot) {
		return fmt.Errorf("data_dir %q must not be a filesystem volume root", dataDir)
	}

	userHome, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve current user home for data_dir isolation: %w", err)
	}
	resolvedUserHome, err := canonicalPath(userHome)
	if err != nil {
		return fmt.Errorf("resolve current user home for data_dir isolation: %w", err)
	}
	if pathInside(dataDir, resolvedUserHome) {
		return fmt.Errorf("data_dir %q must not be the current user home or one of its parent directories", dataDir)
	}

	defaultCodexHome, err := canonicalPath(filepath.Join(userHome, ".codex"))
	if err != nil {
		return fmt.Errorf("resolve current user's default Codex home for data_dir isolation: %w", err)
	}
	if pathsOverlap(dataDir, defaultCodexHome) {
		return fmt.Errorf("data_dir %q must not overlap current user's default Codex home %q", dataDir, defaultCodexHome)
	}

	inheritedCodexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if inheritedCodexHome == "" {
		return nil
	}
	resolvedInheritedHome, err := canonicalPath(inheritedCodexHome)
	if err != nil {
		return fmt.Errorf("resolve startup environment CODEX_HOME for data_dir isolation: %w", err)
	}
	if pathsOverlap(dataDir, resolvedInheritedHome) {
		return fmt.Errorf("data_dir %q must not overlap startup environment CODEX_HOME %q", dataDir, resolvedInheritedHome)
	}
	return nil
}

func validateCodexHomeIsolation(codexHome string) error {
	volumeRoot := filesystemVolumeRoot(codexHome)
	if pathsEqual(codexHome, volumeRoot) {
		return fmt.Errorf("codex.home %q must not be a filesystem volume root", codexHome)
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve current user home for Codex isolation: %w", err)
	}
	defaultCodexHome, err := canonicalPath(filepath.Join(userHome, ".codex"))
	if err != nil {
		return fmt.Errorf("resolve current user's default Codex home: %w", err)
	}
	if pathsOverlap(codexHome, defaultCodexHome) {
		return fmt.Errorf("codex.home %q must not overlap current user's default Codex home %q", codexHome, defaultCodexHome)
	}

	inheritedCodexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if inheritedCodexHome == "" {
		return nil
	}
	resolvedInheritedHome, err := canonicalPath(inheritedCodexHome)
	if err != nil {
		return fmt.Errorf("resolve startup environment CODEX_HOME: %w", err)
	}
	if pathsOverlap(codexHome, resolvedInheritedHome) {
		return fmt.Errorf("codex.home %q must not overlap startup environment CODEX_HOME %q", codexHome, resolvedInheritedHome)
	}
	return nil
}

func canonicalPath(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	path = filepath.Clean(path)
	current := path
	tail := make([]string, 0)
	for {
		resolved, resolveErr := filepath.EvalSymlinks(current)
		if resolveErr == nil {
			for index := len(tail) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, tail[index])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(resolveErr, os.ErrNotExist) {
			return "", resolveErr
		}
		parent := filepath.Dir(current)
		if parent == current {
			return path, nil
		}
		tail = append(tail, filepath.Base(current))
		current = parent
	}
}

func pathInside(base, candidate string) bool {
	relative, err := filepath.Rel(base, candidate)
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

func pathsOverlap(first, second string) bool {
	return pathInside(first, second) || pathInside(second, first)
}

func pathsEqual(first, second string) bool {
	return pathInside(first, second) && pathInside(second, first)
}

func filesystemVolumeRoot(path string) string {
	return filepath.Clean(filepath.VolumeName(path) + string(filepath.Separator))
}

func parseDuration(value string, fallback time.Duration, field string) (time.Duration, error) {
	if strings.TrimSpace(value) == "" {
		return fallback, nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("parse %s: %w", field, err)
	}
	return duration, nil
}

func normalizeList(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func toSet(values []string) map[string]struct{} {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		set[value] = struct{}{}
	}
	return set
}
