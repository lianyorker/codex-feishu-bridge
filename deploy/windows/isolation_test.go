package windows_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestInstallerUsesSeparateVirtualAccountsAndNamedPipeACL(t *testing.T) {
	script := readInstaller(t)
	for _, required := range []string{
		`$workerService = "CodexFeishuWorker"`,
		`$gatewayService = "CodexFeishuGateway"`,
		`"NT SERVICE\$Name"`,
		`Get-ServiceSID $workerService`,
		`Get-ServiceSID $gatewayService`,
		`$pipeSDDL = "D:P`,
		`CFB_PIPE_SDDL=$pipeSDDL`,
		`Set-ExactACL $WorkerRoot`,
		`$arguments = @($Path, "/inheritance:r", "/grant:r") + $Rules`,
		`Grant-ConfiguredWorkspaceACLs $workerConfig $workerSID`,
		`"*$($WorkerSID):(OI)(CI)(M)"`,
		`Set-RegistryEnvironment $workerService`,
		`Set-RegistryEnvironment $gatewayService`,
		`$workerEnvironment.Add("$name=$($workerValues[$name])")`,
		`$upperName.StartsWith("FEISHU_")`,
		`gateway.env contains unexpected variable`,
	} {
		if !strings.Contains(script, required) {
			t.Errorf("Windows installer is missing %q", required)
		}
	}
}

func TestInstallerUsesCompatibleNativeAndRegistryHandles(t *testing.T) {
	script := readInstaller(t)
	for _, required := range []string{
		`function Test-LegacyNativeArgumentPassing`,
		`function ConvertTo-SCImagePathArgument`,
		`Get-Variable -Name PSNativeCommandArgumentPassing`,
		`[string]$argumentPassing.Value -eq "Legacy"`,
		`return $ImagePath.Replace('"', '\"')`,
		`function Get-NativeEmptyArgument`,
		`return '""'`,
		`$imagePathArgument = ConvertTo-SCImagePathArgument $quotedBinary`,
		`$emptyArgument = Get-NativeEmptyArgument`,
		`"password=", $emptyArgument`,
		`[Microsoft.Win32.RegistryKey]::OpenBaseKey(`,
		`$baseKey.OpenSubKey(`,
		`[Microsoft.Win32.RegistryKeyPermissionCheck]::ReadWriteSubTree`,
		`[Security.AccessControl.RegistryRights]::ChangePermissions`,
		`$key.Dispose()`,
		`$baseKey.Dispose()`,
	} {
		if !strings.Contains(script, required) {
			t.Errorf("Windows installer compatibility handling is missing %q", required)
		}
	}
	if strings.Contains(strings.ToLower(script), `get-item -literalpath $keypath`) {
		t.Fatal("Windows installer reintroduced a read-only registry provider handle")
	}
}

func TestInstallerDoesNotReplaceHostWorkspaceACLs(t *testing.T) {
	script := readInstaller(t)
	if strings.Contains(script, `Set-ExactACL $resolvedPath`) {
		t.Fatal("Windows installer replaces the existing workspace ACL")
	}
	for _, required := range []string{
		`throw "workspace $($workspace.Name) does not exist: $resolvedPath"`,
		`@($resolvedPath, "/grant:r", "*$($WorkerSID):(OI)(CI)(M)")`,
	} {
		if !strings.Contains(script, required) {
			t.Errorf("Windows installer workspace ACL handling is missing %q", required)
		}
	}
}

func TestWindowsExampleUsesWorkerPrivatePathsAndWorkspaceRoot(t *testing.T) {
	contents, err := os.ReadFile("../../docs/config.example.json")
	if err != nil {
		t.Fatal(err)
	}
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
	if err := json.Unmarshal(contents, &config); err != nil {
		t.Fatalf("decode Windows example: %v", err)
	}
	if config.DefaultWorkspace != "all-projects" || config.Workspaces["all-projects"] != `C:\ProgramData\CodexFeishuWorker\workspaces` {
		t.Fatalf("Windows workspace boundary = %q, %#v", config.DefaultWorkspace, config.Workspaces)
	}
	if config.DataDir != `C:\ProgramData\CodexFeishuWorker\data` || config.Codex.Home != `C:\ProgramData\CodexFeishuWorker\codex-home` {
		t.Fatalf("Worker private paths = %q, %q", config.DataDir, config.Codex.Home)
	}
	if config.Codex.Sandbox != "workspace-write" || config.Codex.ApprovalPolicy != "on-request" || config.Codex.AutoApprove {
		t.Fatalf("unsafe Windows Codex policy: %+v", config.Codex)
	}
}

func TestInstallerDoesNotPersistSecretsGlobally(t *testing.T) {
	script := readInstaller(t)
	for _, forbidden := range []string{"setx", "MachineEnvironment", "CODEX_HOME=", "FEISHU_APP_SECRET=$($worker"} {
		if strings.Contains(script, forbidden) {
			t.Errorf("Windows installer contains forbidden secret/config propagation %q", forbidden)
		}
	}
}

func TestInstallerPassesProviderEnvironmentOnlyToWorker(t *testing.T) {
	script := readInstaller(t)
	if !strings.Contains(script, `Set-RegistryEnvironment $workerService $workerEnvironment.ToArray()`) {
		t.Fatal("Windows installer does not pass the isolated Worker environment")
	}
	if strings.Contains(script, `Set-RegistryEnvironment $gatewayService $workerEnvironment`) {
		t.Fatal("Windows installer passes Worker provider environment to Gateway")
	}
}

func readInstaller(t *testing.T) string {
	t.Helper()
	contents, err := os.ReadFile("install-windows.ps1")
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}
