//go:build windows

package windows_test

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const argvProbeOutputEnv = "CFB_WINDOWS_INSTALLER_ARGV_PROBE_OUTPUT"

func TestMain(m *testing.M) {
	if outputPath := os.Getenv(argvProbeOutputEnv); outputPath != "" {
		os.Exit(runArgvProbe(outputPath))
	}
	os.Exit(m.Run())
}

func runArgvProbe(outputPath string) int {
	file, err := os.OpenFile(outputPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 2
	}
	encoded, err := json.Marshal(os.Args[1:])
	if err == nil {
		_, err = file.Write(append(encoded, '\n'))
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return 2
	}
	return 0
}

func TestInstallerPreservesSCArgumentsAcrossNativeArgumentModes(t *testing.T) {
	installerPath, err := filepath.Abs("install-windows.ps1")
	if err != nil {
		t.Fatal(err)
	}
	tempDir := t.TempDir()
	probePath := filepath.Join(tempDir, "argv-probe.exe")
	copyExecutable(t, probePath)
	harnessPath := filepath.Join(tempDir, "installer-argv-harness.ps1")
	if err := os.WriteFile(harnessPath, []byte(nativeArgumentHarness), 0o600); err != nil {
		t.Fatal(err)
	}

	powerShell, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Fatalf("Windows PowerShell 5.1 is required: %v", err)
	}
	type shellCase struct {
		name  string
		shell string
		mode  string
	}
	tests := []shellCase{
		{name: "Windows PowerShell 5.1", shell: powerShell, mode: "Default"},
	}
	if pwsh, err := exec.LookPath("pwsh.exe"); err == nil {
		tests = append(tests,
			shellCase{name: "PowerShell default", shell: pwsh, mode: "Default"},
			shellCase{name: "PowerShell Legacy", shell: pwsh, mode: "Legacy"},
		)
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			outputPath := filepath.Join(tempDir, strings.ReplaceAll(test.name, " ", "-")+".jsonl")
			cmd := exec.Command(
				test.shell,
				"-NoProfile",
				"-NonInteractive",
				"-ExecutionPolicy", "Bypass",
				"-File", harnessPath,
				"-InstallerPath", installerPath,
				"-ProbePath", probePath,
				"-NativeArgumentMode", test.mode,
			)
			cmd.Env = append(os.Environ(), argvProbeOutputEnv+"="+outputPath)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("run installer argument harness: %v\n%s", err, output)
			}

			calls := readProbeCalls(t, outputPath)
			var createCall, configCall []string
			for _, call := range calls {
				if len(call) == 0 {
					continue
				}
				switch call[0] {
				case "create":
					createCall = call
				case "config":
					configCall = call
				}
			}
			if createCall == nil {
				t.Fatalf("probe calls do not contain sc.exe create: %#v", calls)
			}
			if configCall == nil {
				t.Fatalf("probe calls do not contain sc.exe config: %#v", calls)
			}
			const serviceName = "CodexFeishuWorkerArgvTest"
			const imagePath = `"C:\Program Files\Codex Feishu Bridge\worker.exe" "-config" "C:\ProgramData\Codex Feishu Bridge\worker.json" "-ipc" "\\.\pipe\codex-feishu-bridge-worker"`
			wantCreate := []string{
				"create",
				serviceName,
				"binPath=",
				imagePath,
				"start=",
				"auto",
				"obj=",
				`NT SERVICE\` + serviceName,
			}
			if !reflect.DeepEqual(createCall, wantCreate) {
				t.Fatalf("sc.exe create argv = %#v, want %#v", createCall, wantCreate)
			}
			wantConfig := []string{
				"config",
				serviceName,
				"binPath=",
				imagePath,
				"start=",
				"auto",
				"obj=",
				`NT SERVICE\` + serviceName,
				"password=",
				"",
			}
			if !reflect.DeepEqual(configCall, wantConfig) {
				t.Fatalf("sc.exe config argv = %#v, want %#v", configCall, wantConfig)
			}
		})
	}
}

func copyExecutable(t *testing.T, destination string) {
	t.Helper()
	sourcePath, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	destinationFile, err := os.OpenFile(destination, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(destinationFile, source); err != nil {
		destinationFile.Close()
		t.Fatal(err)
	}
	if err := destinationFile.Close(); err != nil {
		t.Fatal(err)
	}
}

func readProbeCalls(t *testing.T, path string) [][]string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var calls [][]string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var call []string
		if err := json.Unmarshal(scanner.Bytes(), &call); err != nil {
			t.Fatalf("decode argv probe output %q: %v", scanner.Text(), err)
		}
		calls = append(calls, call)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return calls
}

const nativeArgumentHarness = `param(
    [Parameter(Mandatory = $true)][string]$InstallerPath,
    [Parameter(Mandatory = $true)][string]$ProbePath,
    [ValidateSet("Default", "Legacy")][string]$NativeArgumentMode = "Default"
)

$ErrorActionPreference = "Stop"
Set-StrictMode -Version Latest

$tokens = $null
$parseErrors = $null
$installerAST = [System.Management.Automation.Language.Parser]::ParseFile(
    $InstallerPath,
    [ref]$tokens,
    [ref]$parseErrors
)
if ($parseErrors.Count -ne 0) {
    throw "installer parse failed: $($parseErrors[0].Message)"
}
$functionASTs = $installerAST.FindAll({
    param($node)
    $node -is [System.Management.Automation.Language.FunctionDefinitionAst]
}, $true)
foreach ($functionAST in $functionASTs) {
    Invoke-Expression $functionAST.Extent.Text
}
if ($null -eq (Get-Command ConvertTo-SCImagePathArgument -CommandType Function -ErrorAction SilentlyContinue)) {
    throw "installer is missing ConvertTo-SCImagePathArgument"
}

if ($NativeArgumentMode -eq "Legacy") {
    $global:PSNativeCommandArgumentPassing = "Legacy"
}
$script:ArgvProbePath = $ProbePath
$script:GetServiceCallCount = 0
function Invoke-Native {
    param([string]$FilePath, [string[]]$Arguments)
    & $script:ArgvProbePath @Arguments | Out-Null
    if ($LASTEXITCODE -ne 0) {
        throw "argv probe exited with code $LASTEXITCODE"
    }
}
function Get-Service {
    param([string]$Name, [System.Management.Automation.ActionPreference]$ErrorAction)
    $script:GetServiceCallCount += 1
    if ($script:GetServiceCallCount -eq 1) {
        return $null
    }
    return [PSCustomObject]@{ Status = "Stopped" }
}
function Stop-Service {
    param(
        [string]$Name,
        [switch]$Force,
        [System.Management.Automation.ActionPreference]$ErrorAction
    )
}

Ensure-ServiceDefinition "CodexFeishuWorkerArgvTest" "C:\Program Files\Codex Feishu Bridge\worker.exe" @("-config", "C:\ProgramData\Codex Feishu Bridge\worker.json", "-ipc", "\\.\pipe\codex-feishu-bridge-worker")
Ensure-ServiceDefinition "CodexFeishuWorkerArgvTest" "C:\Program Files\Codex Feishu Bridge\worker.exe" @("-config", "C:\ProgramData\Codex Feishu Bridge\worker.json", "-ipc", "\\.\pipe\codex-feishu-bridge-worker")
`
