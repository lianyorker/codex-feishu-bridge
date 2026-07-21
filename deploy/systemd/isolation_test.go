package systemd_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestUnitsUseSeparateAccountsAndCredentialBoundaries(t *testing.T) {
	worker := readFile(t, "codex-feishu-worker.service")
	for _, setting := range []string{
		"User=codex-feishu-worker",
		"Group=codex-feishu-ipc",
		"SupplementaryGroups=codex-feishu-worker",
		"EnvironmentFile=/etc/codex-feishu-bridge/worker.env",
		"ExecStart=/usr/local/bin/codex-feishu-worker -config /etc/codex-feishu-bridge/worker.json -ipc /run/codex-feishu-bridge/worker.sock",
		"ReadWritePaths=/var/lib/codex-feishu-worker /srv/codex-workspaces /run/codex-feishu-bridge",
		"InaccessiblePaths=/etc/codex-feishu-bridge/gateway.env",
		"RuntimeDirectoryMode=0750",
		"NoNewPrivileges=true",
		"ProtectSystem=strict",
		"ProtectHome=true",
	} {
		if !strings.Contains(worker, setting) {
			t.Errorf("worker unit is missing %q", setting)
		}
	}
	if strings.Contains(worker, "FEISHU_APP_") || strings.Contains(worker, "CODEX_HOME=") {
		t.Error("worker unit must not receive Feishu credentials or parent CODEX_HOME")
	}

	gateway := readFile(t, "codex-feishu-gateway.service")
	for _, setting := range []string{
		"Requires=codex-feishu-worker.service",
		"User=codex-feishu-gateway",
		"Group=codex-feishu-ipc",
		"EnvironmentFile=/etc/codex-feishu-bridge/gateway.env",
		"ExecStart=/usr/local/bin/codex-feishu-gateway -ipc /run/codex-feishu-bridge/worker.sock",
		"InaccessiblePaths=/srv/codex-workspaces /var/lib/codex-feishu-worker /etc/codex-feishu-bridge/worker.json /etc/codex-feishu-bridge/worker.env",
		"NoNewPrivileges=true",
		"ProtectSystem=strict",
		"ProtectHome=true",
	} {
		if !strings.Contains(gateway, setting) {
			t.Errorf("gateway unit is missing %q", setting)
		}
	}
	if strings.Contains(gateway, "CODEX_HOME=") {
		t.Error("gateway unit must not receive CODEX_HOME")
	}
}

func TestInstallerCreatesOnlyTheApprovedSharedGroup(t *testing.T) {
	installer := readFile(t, "install-linux.sh")
	for _, statement := range []string{
		`worker_user="codex-feishu-worker"`,
		`gateway_user="codex-feishu-gateway"`,
		`ipc_group="codex-feishu-ipc"`,
		`usermod -a -G "${ipc_group}" "${user}"`,
		`unsafe supplementary group`,
		`must use /nonexistent and /usr/sbin/nologin`,
		`install -d -m 0700 -o "${worker_user}" -g "${worker_group}" "${state_dir}"`,
		`install -d -m 0750 -o "${worker_user}" -g "${worker_group}" "${workspace_root}"`,
	} {
		if !strings.Contains(installer, statement) {
			t.Errorf("installer is missing %q", statement)
		}
	}
	for _, forbidden := range []string{"chmod 777", "docker", "wheel", "sudoers"} {
		if strings.Contains(installer, forbidden) {
			t.Errorf("installer contains forbidden privilege expansion %q", forbidden)
		}
	}
}

func TestInstallerCreatesMatchingSeparatedSecrets(t *testing.T) {
	installer := readFile(t, "install-linux.sh")
	for _, statement := range []string{
		`gateway_env="${config_dir}/gateway.env"`,
		`worker_env="${config_dir}/worker.env"`,
		`gateway.env and worker.env require the same CFB_IPC_SECRET`,
		`FEISHU_APP_ID=\nFEISHU_APP_SECRET=\nCFB_IPC_SECRET=%s`,
		`printf 'CFB_IPC_SECRET=%s\n'`,
		`chmod 0600 "${gateway_env}" "${worker_env}"`,
		`validate_env_file "${worker_env}" worker`,
		`validate_env_file "${gateway_env}" gateway`,
		`reserved Worker variable`,
		`unexpected Gateway variable`,
	} {
		if !strings.Contains(installer, statement) {
			t.Errorf("installer is missing %q", statement)
		}
	}
}

func TestLinuxGuideDocumentsRealGatewayWorkerIsolation(t *testing.T) {
	guide := readFile(t, "../../docs/使用教程（Linux）.md")
	for _, statement := range []string{
		"codex-feishu-worker",
		"codex-feishu-gateway",
		"codex-feishu-ipc",
		"worker.ready",
		"CFB_IPC_SECRET",
		"InaccessiblePaths",
		"不同 OS 账户",
	} {
		if !strings.Contains(guide, statement) {
			t.Errorf("Linux guide is missing %q", statement)
		}
	}
}

func TestLinuxExampleUsesWorkerPrivatePathsAndWorkspaceRoot(t *testing.T) {
	contents := readFile(t, "../../docs/config.example.linux.json")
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
		t.Fatalf("decode Linux example: %v", err)
	}
	if config.DefaultWorkspace != "all-projects" || config.Workspaces["all-projects"] != "/srv/codex-workspaces" {
		t.Fatalf("Linux workspace boundary = %q, %#v", config.DefaultWorkspace, config.Workspaces)
	}
	if config.DataDir != "/var/lib/codex-feishu-worker/data" || config.Codex.Home != "/var/lib/codex-feishu-worker/codex-home" {
		t.Fatalf("worker private paths = %q, %q", config.DataDir, config.Codex.Home)
	}
	if config.Codex.Sandbox != "workspace-write" || config.Codex.ApprovalPolicy != "on-request" || config.Codex.AutoApprove {
		t.Fatalf("unsafe Linux Codex policy: %+v", config.Codex)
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
