package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLoad(t *testing.T) {
	workspace := t.TempDir()
	configDir := t.TempDir()
	path := filepath.Join(configDir, "config.json")
	content := `{
  "default_workspace":"main",
  "workspaces":{"main":` + quoteJSON(workspace) + `},
  "allowed_open_ids":[" ou_1 ","ou_1"],
  "data_dir":"state",
  "task_timeout":"10m",
  "approval_timeout":"2m",
  "codex":{}
}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Codex.Mode != CodexModeIsolated || cfg.Codex.Bin != defaultCodexBin() || cfg.Codex.ReasoningEffort != "medium" || cfg.TaskTimeout != 10*time.Minute {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.Codex.AutoApprove {
		t.Fatal("Codex.AutoApprove = true, want false")
	}
	if cfg.Codex.AllowFullAccess {
		t.Fatal("Codex.AllowFullAccess = true, want false")
	}
	if cfg.Codex.ApprovalPolicy != "on-request" || cfg.Codex.ApprovalsReviewer != "user" {
		t.Fatalf("approval defaults = policy %q reviewer %q", cfg.Codex.ApprovalPolicy, cfg.Codex.ApprovalsReviewer)
	}
	if want := filepath.Join(configDir, "state", "codex-home"); cfg.Codex.Home != want {
		t.Fatalf("Codex.Home = %q, want %q", cfg.Codex.Home, want)
	}
	if !cfg.IsUserAllowed("ou_1") || cfg.IsUserAllowed("ou_2") {
		t.Fatal("user allowlist mismatch")
	}
	if want := filepath.Join(configDir, "state"); cfg.DataDir != want {
		t.Fatalf("DataDir = %q, want %q", cfg.DataDir, want)
	}
}

func TestLoadHostModeUsesInheritedCodexHome(t *testing.T) {
	workspace := t.TempDir()
	hostCodexHome := t.TempDir()
	path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "codex":{"mode":"host"}
}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	t.Setenv("CODEX_HOME", hostCodexHome)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want, err := canonicalPath(hostCodexHome)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Codex.Mode != CodexModeHost || cfg.Codex.Home != want {
		t.Fatalf("host Codex config = %+v, want mode=%q home=%q", cfg.Codex, CodexModeHost, want)
	}
}

func TestLoadHostModeUsesDefaultUserCodexHome(t *testing.T) {
	workspace := t.TempDir()
	userHome := t.TempDir()
	setTestUserHome(t, userHome)
	t.Setenv("CODEX_HOME", "")
	path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "codex":{"mode":"host"}
}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want, err := canonicalPath(filepath.Join(userHome, ".codex"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Codex.Home != want {
		t.Fatalf("Codex.Home = %q, want %q", cfg.Codex.Home, want)
	}
}

func TestLoadHostModeRejectsExplicitCodexHome(t *testing.T) {
	workspace := t.TempDir()
	path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "codex":{"mode":"host","home":`+quoteJSON(t.TempDir())+`}
}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "codex.home must not be set") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadRejectsUnknownCodexMode(t *testing.T) {
	workspace := t.TempDir()
	path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "codex":{"mode":"shared"}
}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "codex.mode must be isolated or host") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadHostModeAllowsWorkspaceInsideHostCodexHome(t *testing.T) {
	hostCodexHome := t.TempDir()
	workspace := filepath.Join(hostCodexHome, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "codex":{"mode":"host"}
}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	t.Setenv("CODEX_HOME", hostCodexHome)
	if _, err := Load(path); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadDangerFullAccessRequiresHostOptIn(t *testing.T) {
	workspace := t.TempDir()
	tests := []struct {
		name      string
		codex     string
		wantError string
	}{
		{
			name:  "host with opt in",
			codex: `{"mode":"host","sandbox":"danger-full-access","allow_full_access":true}`,
		},
		{
			name:      "host without opt in",
			codex:     `{"mode":"host","sandbox":"danger-full-access"}`,
			wantError: "codex.sandbox danger-full-access requires codex.allow_full_access=true",
		},
		{
			name:      "isolated with opt in",
			codex:     `{"mode":"isolated","sandbox":"danger-full-access","allow_full_access":true}`,
			wantError: "codex.allow_full_access=true requires codex.mode=host",
		},
		{
			name:      "isolated opt in without full sandbox",
			codex:     `{"mode":"isolated","sandbox":"workspace-write","allow_full_access":true}`,
			wantError: "codex.allow_full_access=true requires codex.mode=host",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "codex":`+test.codex+`
}`)
			t.Setenv("FEISHU_APP_ID", "cli_test")
			t.Setenv("FEISHU_APP_SECRET", "secret")
			t.Setenv("CODEX_HOME", t.TempDir())

			cfg, err := Load(path)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("Load() error = %v, want %q", err, test.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.Codex.Mode != CodexModeHost || cfg.Codex.Sandbox != "danger-full-access" || !cfg.Codex.AllowFullAccess {
				t.Fatalf("Codex config = %+v, want opted-in host full access", cfg.Codex)
			}
		})
	}
}

func TestLoadWorkerDoesNotReadOrRequireFeishuCredentials(t *testing.T) {
	workspace := t.TempDir()
	configDir := t.TempDir()
	path := filepath.Join(configDir, "worker.json")
	content := `{
  "default_workspace":"main",
  "workspaces":{"main":` + quoteJSON(workspace) + `},
  "allowed_open_ids":["ou_1"],
  "data_dir":"state",
  "codex":{}
}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FEISHU_APP_ID", "")
	t.Setenv("FEISHU_APP_SECRET", "")
	cfg, err := LoadWorker(path)
	if err != nil {
		t.Fatalf("LoadWorker() error = %v", err)
	}
	if cfg.Feishu.AppID != "" || cfg.Feishu.AppSecret != "" {
		t.Fatalf("LoadWorker() populated Feishu credentials: %+v", cfg.Feishu)
	}
}

func TestLoadRejectsUnknownField(t *testing.T) {
	path := writeTestConfig(t, `{"unknown":true}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadRejectsTrailingJSONValue(t *testing.T) {
	path := writeTestConfig(t, `{}`+"\n"+`{"default_workspace":"ignored"}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "multiple JSON values") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadAcceptsUTF8BOM(t *testing.T) {
	workspace := t.TempDir()
	content := `{
  "default_workspace":"main",
  "workspaces":{"main":` + quoteJSON(workspace) + `},
  "allowed_open_ids":["ou_1"]
}`
	path := writeTestConfig(t, string([]byte{0xef, 0xbb, 0xbf})+content)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	if _, err := Load(path); err != nil {
		t.Fatalf("Load() UTF-8 BOM error = %v", err)
	}
}

func TestLoadRejectsAutoApprove(t *testing.T) {
	workspace := t.TempDir()
	path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "codex":{"auto_approve":true}
}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "auto_approve=true is no longer supported") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadAcceptsAutoReviewApprovalsReviewer(t *testing.T) {
	workspace := t.TempDir()
	path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "codex":{"approvals_reviewer":"auto_review"}
}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Codex.ApprovalsReviewer != "auto_review" {
		t.Fatalf("Codex.ApprovalsReviewer = %q, want auto_review", cfg.Codex.ApprovalsReviewer)
	}
}

func TestLoadAcceptsNeverApprovalPolicy(t *testing.T) {
	workspace := t.TempDir()
	path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "codex":{"approval_policy":"never"}
}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Codex.ApprovalPolicy != "never" {
		t.Fatalf("Codex.ApprovalPolicy = %q, want never", cfg.Codex.ApprovalPolicy)
	}
}

func TestLoadRejectsInvalidApprovalConfiguration(t *testing.T) {
	workspace := t.TempDir()
	tests := []struct {
		name      string
		codex     string
		wantError string
	}{
		{name: "reviewer", codex: `{"approvals_reviewer":"robot"}`, wantError: "codex.approvals_reviewer must be user or auto_review"},
		{name: "policy", codex: `{"approval_policy":"always"}`, wantError: "codex.approval_policy must be untrusted, on-request, or never"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "codex":`+test.codex+`
}`)
			t.Setenv("FEISHU_APP_ID", "cli_test")
			t.Setenv("FEISHU_APP_SECRET", "secret")
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("Load() error = %v, want %q", err, test.wantError)
			}
		})
	}
}

func TestLoadDoesNotExposeSecret(t *testing.T) {
	path := writeTestConfig(t, `{}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "top-secret")
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error")
	}
	if strings.Contains(err.Error(), "top-secret") {
		t.Fatalf("error leaked secret: %v", err)
	}
}

func TestLoadRejectsConfigInsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "config.json")
	content := `{
  "default_workspace":"main",
  "workspaces":{"main":` + quoteJSON(workspace) + `},
  "allowed_open_ids":["ou_1"],
  "data_dir":` + quoteJSON(t.TempDir()) + `
}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "config file must be outside workspace") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadRejectsDataDirInsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	configDir := t.TempDir()
	path := filepath.Join(configDir, "config.json")
	content := `{
  "default_workspace":"main",
  "workspaces":{"main":` + quoteJSON(workspace) + `},
  "allowed_open_ids":["ou_1"],
  "data_dir":` + quoteJSON(filepath.Join(workspace, "bridge-data")) + `
}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "data_dir must be outside workspace") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadRejectsDataDirContainingWorkspace(t *testing.T) {
	privateRoot := t.TempDir()
	workspace := filepath.Join(privateRoot, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "data_dir":`+quoteJSON(privateRoot)+`
}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	t.Setenv("CODEX_HOME", "")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "data_dir must not contain workspace") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadRejectsDataDirContainingConfigFile(t *testing.T) {
	dataDir := t.TempDir()
	workspace := t.TempDir()
	path := filepath.Join(dataDir, "config.json")
	content := `{
  "default_workspace":"main",
  "workspaces":{"main":` + quoteJSON(workspace) + `},
  "allowed_open_ids":["ou_1"],
  "data_dir":` + quoteJSON(dataDir) + `
}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	t.Setenv("CODEX_HOME", "")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "data_dir must not contain the config file") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadRejectsCodexHomeInsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	configDir := t.TempDir()
	path := filepath.Join(configDir, "config.json")
	content := `{
  "default_workspace":"main",
  "workspaces":{"main":` + quoteJSON(workspace) + `},
  "allowed_open_ids":["ou_1"],
  "codex":{"home":` + quoteJSON(filepath.Join(workspace, ".codex")) + `}
}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "codex.home must be outside workspace") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadRejectsCodexHomeContainingWorkspace(t *testing.T) {
	privateRoot := t.TempDir()
	workspace := filepath.Join(privateRoot, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "codex":{"home":`+quoteJSON(privateRoot)+`}
}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	t.Setenv("CODEX_HOME", "")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "codex.home must not contain workspace") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadRejectsBroadDataDirectories(t *testing.T) {
	userHome := t.TempDir()
	setTestUserHome(t, userHome)
	t.Setenv("CODEX_HOME", "")
	tests := []struct {
		name      string
		dataDir   string
		wantError string
	}{
		{name: "user home", dataDir: userHome, wantError: "current user home or one of its parent directories"},
		{name: "parent of user home", dataDir: filepath.Dir(userHome), wantError: "current user home or one of its parent directories"},
		{name: "filesystem volume root", dataDir: filesystemVolumeRoot(userHome), wantError: "filesystem volume root"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Load(writeDataDirIsolationTestConfig(t, test.dataDir))
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("Load() error = %v, want %q", err, test.wantError)
			}
		})
	}
}

func TestLoadRejectsDataDirOverlappingDefaultCodexHome(t *testing.T) {
	userHome := t.TempDir()
	setTestUserHome(t, userHome)
	t.Setenv("CODEX_HOME", "")
	defaultCodexHome := filepath.Join(userHome, ".codex")
	if err := os.Mkdir(defaultCodexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dataDir := range []string{defaultCodexHome, filepath.Join(defaultCodexHome, "bridge-data")} {
		_, err := Load(writeDataDirIsolationTestConfig(t, dataDir))
		if err == nil || !strings.Contains(err.Error(), "data_dir") || !strings.Contains(err.Error(), "default Codex home") {
			t.Fatalf("Load(%q) error = %v", dataDir, err)
		}
	}
}

func TestLoadRejectsDataDirSymlinkToDefaultCodexHome(t *testing.T) {
	userHome := t.TempDir()
	setTestUserHome(t, userHome)
	t.Setenv("CODEX_HOME", "")
	defaultCodexHome := filepath.Join(userHome, ".codex")
	if err := os.Mkdir(defaultCodexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), "bridge-data")
	if err := os.Symlink(defaultCodexHome, dataDir); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("directory symlink is unavailable on Windows: %v", err)
		}
		t.Fatal(err)
	}
	_, err := Load(writeDataDirIsolationTestConfig(t, dataDir))
	if err == nil || !strings.Contains(err.Error(), "data_dir") || !strings.Contains(err.Error(), "default Codex home") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadRejectsDataDirOverlappingEnvironmentCodexHome(t *testing.T) {
	userHome := t.TempDir()
	setTestUserHome(t, userHome)
	hostCodexHome := t.TempDir()
	t.Setenv("CODEX_HOME", hostCodexHome)
	_, err := Load(writeDataDirIsolationTestConfig(t, filepath.Join(hostCodexHome, "bridge-data")))
	if err == nil || !strings.Contains(err.Error(), "data_dir") || !strings.Contains(err.Error(), "startup environment CODEX_HOME") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadAcceptsDedicatedDataDirInsideUserHome(t *testing.T) {
	userHome := t.TempDir()
	setTestUserHome(t, userHome)
	t.Setenv("CODEX_HOME", "")
	dataDir := filepath.Join(userHome, "AppData", "Local", "CodexFeishuBridge", "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(writeDataDirIsolationTestConfig(t, dataDir))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want, err := canonicalPath(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != want {
		t.Fatalf("DataDir = %q, want %q", cfg.DataDir, want)
	}
}

func TestLoadRejectsCodexHomeOverlappingDefaultHome(t *testing.T) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	defaultCodexHome := filepath.Join(userHome, ".codex")
	tests := []struct {
		name      string
		codexHome string
	}{
		{name: "explicit default path", codexHome: defaultCodexHome},
		{name: "child", codexHome: filepath.Join(defaultCodexHome, "bridge")},
		{name: "parent", codexHome: filepath.Dir(defaultCodexHome)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("CODEX_HOME", "")
			_, err := Load(writeIsolationTestConfig(t, test.codexHome))
			if err == nil || !strings.Contains(err.Error(), "current user's default Codex home") {
				t.Fatalf("Load() error = %v", err)
			}
		})
	}
}

func TestLoadRejectsCodexHomeAtFilesystemVolumeRoot(t *testing.T) {
	userHome := t.TempDir()
	setTestUserHome(t, userHome)
	t.Setenv("CODEX_HOME", "")
	_, err := Load(writeIsolationTestConfig(t, filesystemVolumeRoot(userHome)))
	if err == nil || !strings.Contains(err.Error(), "codex.home") || !strings.Contains(err.Error(), "filesystem volume root") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadRejectsCodexHomeOverlappingEnvironmentHome(t *testing.T) {
	hostRoot := t.TempDir()
	hostCodexHome := filepath.Join(hostRoot, "host-codex-home")
	if err := os.Mkdir(hostCodexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		codexHome string
	}{
		{name: "same", codexHome: hostCodexHome},
		{name: "child", codexHome: filepath.Join(hostCodexHome, "bridge")},
		{name: "parent", codexHome: hostRoot},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("CODEX_HOME", hostCodexHome)
			_, err := Load(writeIsolationTestConfig(t, test.codexHome))
			if err == nil || !strings.Contains(err.Error(), "startup environment CODEX_HOME") {
				t.Fatalf("Load() error = %v", err)
			}
		})
	}
}

func TestLoadRejectsCodexHomeSymlinkToEnvironmentHome(t *testing.T) {
	hostCodexHome := filepath.Join(t.TempDir(), "host-codex-home")
	if err := os.Mkdir(hostCodexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	bridgeCodexHome := filepath.Join(t.TempDir(), "bridge-codex-home")
	if err := os.Symlink(hostCodexHome, bridgeCodexHome); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("directory symlink is unavailable on Windows: %v", err)
		}
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", hostCodexHome)
	_, err := Load(writeIsolationTestConfig(t, bridgeCodexHome))
	if err == nil || !strings.Contains(err.Error(), "startup environment CODEX_HOME") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadAcceptsIndependentCodexHome(t *testing.T) {
	root := t.TempDir()
	hostCodexHome := filepath.Join(root, "host-codex-home")
	bridgeCodexHome := filepath.Join(root, "bridge-codex-home")
	for _, path := range []string{hostCodexHome, bridgeCodexHome} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CODEX_HOME", hostCodexHome)
	cfg, err := Load(writeIsolationTestConfig(t, bridgeCodexHome))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want, err := canonicalPath(bridgeCodexHome)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Codex.Home != want {
		t.Fatalf("Codex.Home = %q, want %q", cfg.Codex.Home, want)
	}
}

func TestLoadRejectsGroupChatsWithoutChatAllowlist(t *testing.T) {
	workspace := t.TempDir()
	configDir := t.TempDir()
	path := filepath.Join(configDir, "config.json")
	content := `{
  "default_workspace":"main",
  "workspaces":{"main":` + quoteJSON(workspace) + `},
  "allowed_open_ids":["ou_1"],
  "allow_group_chats":true
}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "allowed_chat_ids is required") {
		t.Fatalf("Load() error = %v", err)
	}
}

func writeTestConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeIsolationTestConfig(t *testing.T, codexHome string) string {
	t.Helper()
	workspace := t.TempDir()
	path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "codex":{"home":`+quoteJSON(codexHome)+`}
}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	return path
}

func writeDataDirIsolationTestConfig(t *testing.T, dataDir string) string {
	t.Helper()
	workspace := t.TempDir()
	path := writeTestConfig(t, `{
  "default_workspace":"main",
  "workspaces":{"main":`+quoteJSON(workspace)+`},
  "allowed_open_ids":["ou_1"],
  "data_dir":`+quoteJSON(dataDir)+`
}`)
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	return path
}

func setTestUserHome(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", path)
		return
	}
	t.Setenv("HOME", path)
}

func quoteJSON(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	return `"` + value + `"`
}
