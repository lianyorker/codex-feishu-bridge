package launchd_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestLaunchDaemonsUseSeparateAccountsAndCredentialBoundaries(t *testing.T) {
	worker := readFile(t, "com.cinlan.codex-feishu-worker.plist")
	for _, required := range []string{
		"com.cinlan.codex-feishu-worker",
		"_codex_feishu_worker",
		"/Library/Application Support/CodexFeishuBridge/worker.json",
		"/Library/Application Support/CodexFeishuIPC/worker.sock",
		"__CFB_IPC_SECRET__",
		"__WORKER_EXTRA_ENVIRONMENT__",
	} {
		if !strings.Contains(worker, required) {
			t.Errorf("Worker LaunchDaemon is missing %q", required)
		}
	}
	if strings.Contains(worker, "FEISHU_APP_") || strings.Contains(worker, "CODEX_HOME") {
		t.Error("Worker LaunchDaemon must not contain Feishu credentials or CODEX_HOME")
	}

	gateway := readFile(t, "com.cinlan.codex-feishu-gateway.plist")
	for _, required := range []string{
		"com.cinlan.codex-feishu-gateway",
		"_codex_feishu_gateway",
		"/Library/Application Support/CodexFeishuIPC/worker.sock",
		"__FEISHU_APP_ID__",
		"__FEISHU_APP_SECRET__",
		"__CFB_IPC_SECRET__",
	} {
		if !strings.Contains(gateway, required) {
			t.Errorf("Gateway LaunchDaemon is missing %q", required)
		}
	}
	for _, forbidden := range []string{"CODEX_HOME", "CodexFeishuWorker", "worker.json"} {
		if strings.Contains(gateway, forbidden) {
			t.Errorf("Gateway LaunchDaemon contains Worker-only value %q", forbidden)
		}
	}
}

func TestInstallerCreatesPersistentLeastPrivilegeBoundary(t *testing.T) {
	installer := readFile(t, "install-macos.sh")
	for _, required := range []string{
		`worker_user="_codex_feishu_worker"`,
		`gateway_user="_codex_feishu_gateway"`,
		`ipc_group="_codex_feishu_ipc"`,
		`ipc_dir="/Library/Application Support/CodexFeishuIPC"`,
		`install -d -m 2750 -o "${worker_user}" -g "${ipc_group}" "${ipc_dir}"`,
		`chmod 0600 "${worker_env}" "${gateway_env}"`,
		`chmod 0600 "${destination}"`,
		`worker_extra_keys+=("${key}")`,
		`reserved Worker variable ${key} in ${file}`,
		`unexpected variable ${key} in ${file}`,
		`belongs to privileged group`,
		`must use a system GID in range 400-499`,
		`is not a locked hidden system account`,
		`bootstrap system "${worker_plist}"`,
		`bootstrap system "${gateway_plist}"`,
	} {
		if !strings.Contains(installer, required) {
			t.Errorf("macOS installer is missing %q", required)
		}
	}
	for _, forbidden := range []string{"/var/run/codex-feishu-bridge", "chmod 777", "sudoers", "source \"${gateway_env}\""} {
		if strings.Contains(installer, forbidden) {
			t.Errorf("macOS installer contains forbidden isolation behavior %q", forbidden)
		}
	}
}

func TestMacExampleUsesWorkerPrivatePathsAndWorkspaceRoot(t *testing.T) {
	contents := readFile(t, "../../docs/config.example.macos.json")
	var config struct {
		DefaultWorkspace string            `json:"default_workspace"`
		Workspaces       map[string]string `json:"workspaces"`
		DataDir          string            `json:"data_dir"`
		Codex            struct {
			Home           string `json:"home"`
			Sandbox        string `json:"sandbox"`
			ApprovalPolicy string `json:"approval_policy"`
			AutoApprove    bool   `json:"auto_approve"`
		} `json:"codex"`
	}
	if err := json.Unmarshal([]byte(contents), &config); err != nil {
		t.Fatalf("decode macOS example: %v", err)
	}
	if config.DefaultWorkspace != "all-projects" || config.Workspaces["all-projects"] != "/Users/Shared/CodexWorkspaces" {
		t.Fatalf("macOS workspace boundary = %q, %#v", config.DefaultWorkspace, config.Workspaces)
	}
	if config.DataDir != "/Library/Application Support/CodexFeishuWorker/data" || config.Codex.Home != "/Library/Application Support/CodexFeishuWorker/codex-home" {
		t.Fatalf("Worker private paths = %q, %q", config.DataDir, config.Codex.Home)
	}
	if config.Codex.Sandbox != "workspace-write" || config.Codex.ApprovalPolicy != "on-request" || config.Codex.AutoApprove {
		t.Fatalf("unsafe macOS Codex policy: %+v", config.Codex)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}
