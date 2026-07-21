param(
    [string]$InstallDir = "$env:ProgramFiles\CodexFeishuBridge",
    [string]$ConfigDir = "$env:ProgramData\CodexFeishuBridge",
    [string]$WorkerRoot = "$env:ProgramData\CodexFeishuWorker"
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw "run this installer from an elevated PowerShell"
}

$scriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$workerService = "CodexFeishuWorker"
$gatewayService = "CodexFeishuGateway"
$workerBinary = Join-Path $InstallDir "codex-feishu-worker.exe"
$gatewayBinary = Join-Path $InstallDir "codex-feishu-gateway.exe"
$workerConfig = Join-Path $ConfigDir "worker.json"
$workerEnv = Join-Path $ConfigDir "worker.env"
$gatewayEnv = Join-Path $ConfigDir "gateway.env"
$workspaceRoot = Join-Path $WorkerRoot "workspaces"
$ipcEndpoint = "\\.\pipe\codex-feishu-bridge-worker"

function Invoke-Native {
    param([string]$FilePath, [string[]]$Arguments)
    & $FilePath @Arguments | Out-Null
    if ($LASTEXITCODE -ne 0) {
        throw "$FilePath exited with code $LASTEXITCODE"
    }
}

function Test-LegacyNativeArgumentPassing {
    $argumentPassing = Get-Variable -Name PSNativeCommandArgumentPassing -ErrorAction SilentlyContinue
    return $null -eq $argumentPassing -or [string]$argumentPassing.Value -eq "Legacy"
}

function ConvertTo-SCImagePathArgument {
    param([string]$ImagePath)
    if (Test-LegacyNativeArgumentPassing) {
        return $ImagePath.Replace('"', '\"')
    }
    return $ImagePath
}

function Get-NativeEmptyArgument {
    if (Test-LegacyNativeArgumentPassing) {
        return '""'
    }
    return [string]::Empty
}

function Read-EnvFile {
    param([string]$Path)
    $result = @{}
    foreach ($rawLine in Get-Content -LiteralPath $Path -Encoding UTF8) {
        $line = $rawLine.Trim()
        if ($line.Length -eq 0 -or $line.StartsWith("#")) {
            continue
        }
        $separator = $line.IndexOf("=")
        if ($separator -le 0) {
            throw "invalid environment line in ${Path}: $rawLine"
        }
        $name = $line.Substring(0, $separator).Trim()
        if ($name -notmatch '^[A-Za-z_][A-Za-z0-9_]*$') {
            throw "invalid environment variable name ${name} in ${Path}"
        }
        if ($result.ContainsKey($name)) {
            throw "duplicate environment variable ${name} in ${Path}"
        }
        $result[$name] = $line.Substring($separator + 1).Trim()
    }
    return $result
}

function New-IPCSecret {
    $bytes = New-Object byte[] 48
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    try {
        $rng.GetBytes($bytes)
    }
    finally {
        $rng.Dispose()
    }
    return [Convert]::ToBase64String($bytes)
}

function Ensure-ServiceDefinition {
    param([string]$Name, [string]$BinaryPath, [string[]]$Arguments)
    $quotedBinary = '"' + $BinaryPath + '"'
    foreach ($argument in $Arguments) {
        $quotedBinary += ' "' + $argument.Replace('"', '\"') + '"'
    }
    $imagePathArgument = ConvertTo-SCImagePathArgument $quotedBinary
    if ($null -eq (Get-Service -Name $Name -ErrorAction SilentlyContinue)) {
        Invoke-Native sc.exe @("create", $Name, "binPath=", $imagePathArgument, "start=", "auto", "obj=", "NT SERVICE\$Name")
    } else {
        Stop-Service -Name $Name -Force -ErrorAction SilentlyContinue
        $emptyArgument = Get-NativeEmptyArgument
        Invoke-Native sc.exe @("config", $Name, "binPath=", $imagePathArgument, "start=", "auto", "obj=", "NT SERVICE\$Name", "password=", $emptyArgument)
    }
    Invoke-Native sc.exe @("sidtype", $Name, "unrestricted")
    Invoke-Native sc.exe @("failure", $Name, "reset=", "86400", "actions=", "restart/5000/restart/15000/restart/30000")
}

function Get-ServiceSID {
    param([string]$Name)
    $account = New-Object Security.Principal.NTAccount("NT SERVICE", $Name)
    return $account.Translate([Security.Principal.SecurityIdentifier]).Value
}

function Set-RegistryEnvironment {
    param([string]$ServiceName, [string[]]$Environment)
    $keyPath = "SYSTEM\CurrentControlSet\Services\$ServiceName"
    [Security.AccessControl.RegistryRights]$rights = ([Security.AccessControl.RegistryRights]::SetValue -bor [Security.AccessControl.RegistryRights]::ReadPermissions -bor [Security.AccessControl.RegistryRights]::ChangePermissions)
    $baseKey = [Microsoft.Win32.RegistryKey]::OpenBaseKey(
        [Microsoft.Win32.RegistryHive]::LocalMachine,
        [Microsoft.Win32.RegistryView]::Default
    )
    try {
        $key = $baseKey.OpenSubKey(
            $keyPath,
            [Microsoft.Win32.RegistryKeyPermissionCheck]::ReadWriteSubTree,
            $rights
        )
        if ($null -eq $key) {
            throw "service registry key does not exist: HKLM:\$keyPath"
        }
        try {
            $key.SetValue("Environment", [string[]]$Environment, [Microsoft.Win32.RegistryValueKind]::MultiString)
            $acl = New-Object Security.AccessControl.RegistrySecurity
            $acl.SetAccessRuleProtection($true, $false)
            foreach ($sid in @("S-1-5-18", "S-1-5-32-544")) {
                $identity = New-Object Security.Principal.SecurityIdentifier($sid)
                $rule = New-Object Security.AccessControl.RegistryAccessRule(
                    $identity,
                    [Security.AccessControl.RegistryRights]::FullControl,
                    [Security.AccessControl.InheritanceFlags]::ContainerInherit,
                    [Security.AccessControl.PropagationFlags]::None,
                    [Security.AccessControl.AccessControlType]::Allow
                )
                $acl.AddAccessRule($rule)
            }
            $key.SetAccessControl($acl)
        }
        finally {
            $key.Dispose()
        }
    }
    finally {
        $baseKey.Dispose()
    }
}

function Set-ExactACL {
    param([string]$Path, [string[]]$Rules)
    $arguments = @($Path, "/inheritance:r", "/grant:r") + $Rules
    Invoke-Native icacls.exe $arguments
}

function Grant-ConfiguredWorkspaceACLs {
    param([string]$ConfigPath, [string]$WorkerSID)
    $config = Get-Content -LiteralPath $ConfigPath -Raw -Encoding UTF8 | ConvertFrom-Json
    if ($null -eq $config.workspaces) {
        throw "worker config must define workspaces"
    }
    $workspaces = @($config.workspaces.PSObject.Properties)
    if ($workspaces.Count -eq 0) {
        throw "worker config must define at least one workspace"
    }
    foreach ($workspace in $workspaces) {
        $path = [string]$workspace.Value
        if (-not [IO.Path]::IsPathRooted($path)) {
            throw "workspace $($workspace.Name) must use an absolute path: $path"
        }
        $resolvedPath = [IO.Path]::GetFullPath($path)
        if (-not (Test-Path -LiteralPath $resolvedPath -PathType Container)) {
            throw "workspace $($workspace.Name) does not exist: $resolvedPath"
        }
        $arguments = @($resolvedPath, "/grant:r", "*$($WorkerSID):(OI)(CI)(M)")
        Invoke-Native icacls.exe $arguments
    }
}

$legacy = Get-Service -Name "codex-feishu-bridge" -ErrorAction SilentlyContinue
if ($null -ne $legacy -and $legacy.Status -ne "Stopped") {
    throw "stop the legacy codex-feishu-bridge service before upgrading"
}

New-Item -ItemType Directory -Force -Path $InstallDir, $ConfigDir, $WorkerRoot, $workspaceRoot, (Join-Path $WorkerRoot "data"), (Join-Path $WorkerRoot "codex-home") | Out-Null
Copy-Item -LiteralPath (Join-Path $scriptDir "codex-feishu-worker.exe") -Destination $workerBinary -Force
Copy-Item -LiteralPath (Join-Path $scriptDir "codex-feishu-gateway.exe") -Destination $gatewayBinary -Force
if (-not (Test-Path -LiteralPath $workerConfig)) {
    Copy-Item -LiteralPath (Join-Path $scriptDir "worker.example.json") -Destination $workerConfig
}

if ((Test-Path -LiteralPath $workerEnv) -xor (Test-Path -LiteralPath $gatewayEnv)) {
    throw "worker.env and gateway.env must either both exist or both be absent"
}
if (-not (Test-Path -LiteralPath $workerEnv)) {
    $ipcSecret = New-IPCSecret
    Set-Content -LiteralPath $workerEnv -Encoding ascii -Value "CFB_IPC_SECRET=$ipcSecret"
    Set-Content -LiteralPath $gatewayEnv -Encoding ascii -Value @("FEISHU_APP_ID=", "FEISHU_APP_SECRET=", "CFB_IPC_SECRET=$ipcSecret")
}
$workerValues = Read-EnvFile $workerEnv
$gatewayValues = Read-EnvFile $gatewayEnv
if (-not $workerValues.ContainsKey("CFB_IPC_SECRET") -or $workerValues["CFB_IPC_SECRET"].Length -lt 32) {
    throw "worker.env requires CFB_IPC_SECRET with at least 32 bytes"
}
if (-not $gatewayValues.ContainsKey("CFB_IPC_SECRET") -or $gatewayValues["CFB_IPC_SECRET"] -cne $workerValues["CFB_IPC_SECRET"]) {
    throw "gateway.env and worker.env must contain the same CFB_IPC_SECRET"
}
foreach ($name in $workerValues.Keys) {
    $upperName = $name.ToUpperInvariant()
    if ($upperName.StartsWith("FEISHU_") -or $upperName -eq "CODEX_HOME" -or $upperName -eq "CFB_PIPE_SDDL") {
        throw "worker.env contains reserved variable $name"
    }
}
$gatewayAllowed = @("FEISHU_APP_ID", "FEISHU_APP_SECRET", "CFB_IPC_SECRET")
foreach ($name in $gatewayValues.Keys) {
    if ($gatewayAllowed -cnotcontains $name) {
        throw "gateway.env contains unexpected variable $name"
    }
}
foreach ($name in $gatewayAllowed) {
    if (-not $gatewayValues.ContainsKey($name)) {
        throw "gateway.env is missing $name"
    }
}

Ensure-ServiceDefinition $workerService $workerBinary @("-config", $workerConfig, "-ipc", $ipcEndpoint)
Ensure-ServiceDefinition $gatewayService $gatewayBinary @("-ipc", $ipcEndpoint)
Invoke-Native sc.exe @("config", $gatewayService, "depend=", $workerService)
$workerSID = Get-ServiceSID $workerService
$gatewaySID = Get-ServiceSID $gatewayService
$pipeSDDL = "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;$workerSID)(A;;GRGW;;;$gatewaySID)"
$workerEnvironment = New-Object System.Collections.Generic.List[string]
foreach ($name in @($workerValues.Keys | Sort-Object)) {
    $workerEnvironment.Add("$name=$($workerValues[$name])")
}
$workerEnvironment.Add("CFB_PIPE_SDDL=$pipeSDDL")

Set-RegistryEnvironment $workerService $workerEnvironment.ToArray()
Set-RegistryEnvironment $gatewayService @(
    "FEISHU_APP_ID=$($gatewayValues['FEISHU_APP_ID'])",
    "FEISHU_APP_SECRET=$($gatewayValues['FEISHU_APP_SECRET'])",
    "CFB_IPC_SECRET=$($gatewayValues['CFB_IPC_SECRET'])"
)

$systemRule = "*S-1-5-18:(OI)(CI)(F)"
$adminRule = "*S-1-5-32-544:(OI)(CI)(F)"
Set-ExactACL $InstallDir @($systemRule, $adminRule, "*$($workerSID):(OI)(CI)(RX)", "*$($gatewaySID):(OI)(CI)(RX)")
Set-ExactACL $ConfigDir @($systemRule, $adminRule, "*$($workerSID):(OI)(CI)(RX)")
Set-ExactACL $WorkerRoot @($systemRule, $adminRule, "*$($workerSID):(OI)(CI)(F)")
Set-ExactACL $workerEnv @("*S-1-5-18:(F)", "*S-1-5-32-544:(F)")
Set-ExactACL $gatewayEnv @("*S-1-5-18:(F)", "*S-1-5-32-544:(F)")
Grant-ConfiguredWorkspaceACLs $workerConfig $workerSID

Write-Output "Installed Windows services with separate virtual accounts."
Write-Output "Edit $gatewayEnv and rerun this installer to update the protected service environment."
Write-Output "Configure Codex only in $(Join-Path $WorkerRoot 'codex-home'), then start:"
Write-Output "  Start-Service $workerService"
Write-Output "  Start-Service $gatewayService"
