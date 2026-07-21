param(
    [string]$OutputDir = ".\bin",
    [string]$Version = "dev"
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

function Invoke-Tool {
    param(
        [Parameter(Mandatory = $true)]
        [string]$FilePath,
        [string[]]$Arguments = @()
    )

    & $FilePath @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "$FilePath exited with code $LASTEXITCODE"
    }
}

$projectRoot = Split-Path -Parent $MyInvocation.MyCommand.Path
$goCommand = (Get-Command go -CommandType Application -ErrorAction Stop).Source
Push-Location $projectRoot
try {
    Invoke-Tool -FilePath $goCommand -Arguments @("test", "./...")
    Invoke-Tool -FilePath $goCommand -Arguments @("vet", "./...")
    New-Item -ItemType Directory -Force -Path $OutputDir | Out-Null
    $binaries = @(
        @{ Name = "codex-feishu-gateway.exe"; Package = ".\cmd\gateway"; Product = "codex-feishu-gateway" },
        @{ Name = "codex-feishu-worker.exe"; Package = ".\cmd\bridge"; Product = "codex-feishu-worker" }
    )
    $hashLines = New-Object System.Collections.Generic.List[string]
    foreach ($binary in $binaries) {
        $output = Join-Path $OutputDir $binary.Name
        Invoke-Tool -FilePath $goCommand -Arguments @(
            "build",
            "-trimpath",
            "-ldflags", "-s -w -X main.version=$Version",
            "-o", $output,
            $binary.Package
        )
        $versionOutput = (& $output -version).Trim()
        if ($LASTEXITCODE -ne 0 -or $versionOutput -cne "$($binary.Product) $Version") {
            throw "$($binary.Name) version output is '$versionOutput'"
        }
        $hash = (Get-FileHash -Algorithm SHA256 -Path $output).Hash.ToLowerInvariant()
        $hashLines.Add("$hash  $($binary.Name)")
        Write-Output $output
        Write-Output "SHA256 $hash"
    }
    Set-Content -Path (Join-Path $OutputDir "SHA256SUMS") -Value $hashLines -Encoding ascii
}
finally {
    Pop-Location
}
