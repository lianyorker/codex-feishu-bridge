param(
    [Parameter(Mandatory = $true)]
    [ValidatePattern('^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$')]
    [string]$Version,
    [string]$OutputDir,
    [switch]$UseGarble,
    [switch]$SkipChecks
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

function Assert-NativeVersion {
    param(
        [Parameter(Mandatory = $true)]
        [string]$BinaryPath,
        [Parameter(Mandatory = $true)]
        [string]$ExpectedVersion,
        [Parameter(Mandatory = $true)]
        [string]$ProductName
    )

    $startInfo = New-Object System.Diagnostics.ProcessStartInfo
    $startInfo.FileName = $BinaryPath
    $startInfo.Arguments = "-version"
    $startInfo.UseShellExecute = $false
    $startInfo.CreateNoWindow = $true
    $startInfo.RedirectStandardOutput = $true
    $startInfo.RedirectStandardError = $true
    $process = New-Object System.Diagnostics.Process
    try {
        $process.StartInfo = $startInfo
        if (-not $process.Start()) {
            throw "failed to start $BinaryPath -version"
        }
        $standardOutput = $process.StandardOutput.ReadToEnd().Trim()
        $standardError = $process.StandardError.ReadToEnd().Trim()
        $process.WaitForExit()
        if ($process.ExitCode -ne 0) {
            throw "$BinaryPath -version exited with code $($process.ExitCode): $standardError"
        }
        $expectedOutput = "$ProductName $ExpectedVersion"
        if ($standardOutput -cne $expectedOutput) {
            throw "release binary version output is '$standardOutput'; expected '$expectedOutput'"
        }
    }
    finally {
        $process.Dispose()
    }
}

function Get-DirectoryFileHashes {
    param(
        [Parameter(Mandatory = $true)]
        [string]$Root
    )

    $rootPath = [System.IO.Path]::GetFullPath($Root).TrimEnd([char[]]@(
        [System.IO.Path]::DirectorySeparatorChar,
        [System.IO.Path]::AltDirectorySeparatorChar
    )) + [System.IO.Path]::DirectorySeparatorChar
    $hashes = @{}
    foreach ($file in Get-ChildItem -LiteralPath $Root -Recurse -File -Force) {
        $relativePath = $file.FullName.Substring($rootPath.Length).Replace("\", "/")
        $hashes[$relativePath] = (Get-FileHash -Algorithm SHA256 -LiteralPath $file.FullName).Hash
    }
    return $hashes
}

function Assert-DirectoryMatches {
    param(
        [Parameter(Mandatory = $true)]
        [string]$Expected,
        [Parameter(Mandatory = $true)]
        [string]$Actual
    )

    $expectedHashes = Get-DirectoryFileHashes -Root $Expected
    $actualHashes = Get-DirectoryFileHashes -Root $Actual
    $difference = @(Compare-Object -ReferenceObject @($expectedHashes.Keys | Sort-Object) -DifferenceObject @($actualHashes.Keys | Sort-Object))
    if ($difference.Count -ne 0) {
        throw "archive file list differs from staging directory: $($difference | Out-String)"
    }
    foreach ($relativePath in $expectedHashes.Keys) {
        if ($expectedHashes[$relativePath] -ne $actualHashes[$relativePath]) {
            throw "archive file hash differs from staging directory: $relativePath"
        }
    }
}

function Assert-PackageContents {
    param(
        [Parameter(Mandatory = $true)]
        [string]$PackageDir,
        [Parameter(Mandatory = $true)]
        [string[]]$BinaryNames,
        [Parameter(Mandatory = $true)]
        [string]$TargetOS,
        [Parameter(Mandatory = $true)]
        [string]$ExpectedVersion,
        [Parameter(Mandatory = $true)]
        [string]$ProjectRoot,
        [Parameter(Mandatory = $true)]
        [string[]]$DocFiles
    )

    $expectedFiles = New-Object System.Collections.Generic.List[string]
    $sourceFiles = @{}
    foreach ($binaryName in $BinaryNames) {
        $expectedFiles.Add($binaryName)
    }
    foreach ($file in @("README.md", "gateway.env.example", "worker.env.example")) {
        $expectedFiles.Add($file)
        $sourceFiles[$file] = Join-Path $ProjectRoot $file
    }
    foreach ($file in $DocFiles) {
        $relativePath = "docs/$file"
        $expectedFiles.Add($relativePath)
        $sourceFiles[$relativePath] = Join-Path (Join-Path $ProjectRoot "docs") $file
    }

    if ($TargetOS -eq "windows") {
        $windowsFiles = @{
            "worker.example.json" = "docs/config.example.json"
            "install-windows.ps1" = "deploy/windows/install-windows.ps1"
        }
        foreach ($relativePath in $windowsFiles.Keys) {
            $expectedFiles.Add($relativePath)
            $sourceFiles[$relativePath] = Join-Path $ProjectRoot $windowsFiles[$relativePath]
        }
    } elseif ($TargetOS -eq "linux") {
        $linuxFiles = @{
            "worker.example.json"                  = "docs/config.example.linux.json"
            "codex-feishu-worker.service"          = "deploy/systemd/codex-feishu-worker.service"
            "codex-feishu-gateway.service"         = "deploy/systemd/codex-feishu-gateway.service"
            "install-linux.sh"                     = "deploy/systemd/install-linux.sh"
        }
        foreach ($relativePath in $linuxFiles.Keys) {
            $expectedFiles.Add($relativePath)
            $sourceFiles[$relativePath] = Join-Path $ProjectRoot $linuxFiles[$relativePath]
        }
    } elseif ($TargetOS -eq "darwin") {
        $macFiles = @{
            "worker.example.json"                         = "docs/config.example.macos.json"
            "install-macos.sh"                            = "deploy/launchd/install-macos.sh"
            "com.cinlan.codex-feishu-worker.plist"        = "deploy/launchd/com.cinlan.codex-feishu-worker.plist"
            "com.cinlan.codex-feishu-gateway.plist"       = "deploy/launchd/com.cinlan.codex-feishu-gateway.plist"
        }
        foreach ($relativePath in $macFiles.Keys) {
            $expectedFiles.Add($relativePath)
            $sourceFiles[$relativePath] = Join-Path $ProjectRoot $macFiles[$relativePath]
        }
    } else {
        throw "unsupported release target: $TargetOS"
    }

    $actualFiles = Get-DirectoryFileHashes -Root $PackageDir
    $difference = @(Compare-Object -ReferenceObject @($expectedFiles | Sort-Object) -DifferenceObject @($actualFiles.Keys | Sort-Object))
    if ($difference.Count -ne 0) {
        throw "unexpected package file list for ${TargetOS}: $($difference | Out-String)"
    }
    foreach ($relativePath in $expectedFiles) {
        $destinationPath = Join-Path $PackageDir $relativePath
        if ((Get-Item -LiteralPath $destinationPath).Length -eq 0) {
            throw "release file is empty: $destinationPath"
        }
    }
    foreach ($relativePath in $sourceFiles.Keys) {
        $sourceHash = (Get-FileHash -Algorithm SHA256 -LiteralPath $sourceFiles[$relativePath]).Hash
        $destinationHash = (Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $PackageDir $relativePath)).Hash
        if ($sourceHash -ne $destinationHash) {
            throw "release file differs from source: $relativePath"
        }
    }

    foreach ($binaryName in $BinaryNames) {
        $binaryPath = Join-Path $PackageDir $binaryName
        $binaryText = [System.Text.Encoding]::GetEncoding(28591).GetString([System.IO.File]::ReadAllBytes($binaryPath))
        if (-not $binaryText.Contains($ExpectedVersion)) {
            throw "release binary does not contain expected version $ExpectedVersion`: $binaryPath"
        }
    }
}

$projectRoot = Split-Path -Parent $MyInvocation.MyCommand.Path
$resolvedOutputDir = if ([string]::IsNullOrWhiteSpace($OutputDir)) {
    Join-Path (Join-Path $projectRoot "dist") $Version
} else {
    $OutputDir
}
$outputRoot = if ([System.IO.Path]::IsPathRooted($resolvedOutputDir)) {
    [System.IO.Path]::GetFullPath($resolvedOutputDir)
} else {
    [System.IO.Path]::GetFullPath((Join-Path $projectRoot $resolvedOutputDir))
}

$goCommand = (Get-Command go -CommandType Application -ErrorAction Stop).Source
$tarCommand = (Get-Command tar -CommandType Application -ErrorAction Stop).Source
$garbleCommand = $null
if ($UseGarble) {
    $garble = Get-Command garble -CommandType Application -ErrorAction SilentlyContinue
    if ($null -eq $garble) {
        $goPath = (& $goCommand env GOPATH).Trim()
        $garbleName = if ($env:OS -eq "Windows_NT") { "garble.exe" } else { "garble" }
        $garbleCandidate = Join-Path $goPath (Join-Path "bin" $garbleName)
        if (Test-Path -LiteralPath $garbleCandidate -PathType Leaf) {
            $garbleCommand = $garbleCandidate
        } else {
            throw "-UseGarble requires garble v0.16.0. Install it with: go install mvdan.cc/garble@v0.16.0"
        }
    } else {
        $garbleCommand = $garble.Source
    }
    $garbleVersionOutput = (@(& $garbleCommand version 2>&1) -join "`n").Trim()
    if ($LASTEXITCODE -ne 0) {
        throw "$garbleCommand version exited with code $LASTEXITCODE"
    }
    if ($garbleVersionOutput -notmatch "(?m)^mvdan\.cc/garble v0\.16\.0\s*$") {
        throw "-UseGarble requires garble v0.16.0; found: $garbleVersionOutput"
    }
}
$tutorialBaseName = (-join ([char[]]@(0x4f7f, 0x7528, 0x6559, 0x7a0b)))
$tutorialFileName = $tutorialBaseName + ".md"
$tutorialWindowsFileName = $tutorialBaseName + [char]0xff08 + "Windows" + [char]0xff09 + ".md"
$tutorialLinuxFileName = $tutorialBaseName + [char]0xff08 + "Linux" + [char]0xff09 + ".md"
$tutorialMacFileName = $tutorialBaseName + [char]0xff08 + "Mac" + [char]0xff09 + ".md"
$deliveryFileName = (-join ([char[]]@(0x4ea4, 0x4ed8, 0x6587, 0x6863))) + ".md"
$whitelistPrefix = "Codex" + (-join ([char[]]@(0x98de, 0x4e66))) + "Bridge-"
$whitelistSuffix = (-join ([char[]]@(0x767d, 0x540d, 0x5355, 0x914d, 0x7f6e, 0x6559, 0x7a0b))) + ".md"
$whitelistWindowsFileName = $whitelistPrefix + "Windows" + $whitelistSuffix
$whitelistLinuxFileName = $whitelistPrefix + "Linux" + $whitelistSuffix
$whitelistMacFileName = $whitelistPrefix + "Mac" + $whitelistSuffix
$commonPackageFiles = @("README.md", "gateway.env.example", "worker.env.example")
$commonDocFiles = @($tutorialFileName, $deliveryFileName)
$platformDocFiles = @{
    windows = @($tutorialWindowsFileName, $whitelistWindowsFileName)
    linux   = @($tutorialLinuxFileName, $whitelistLinuxFileName)
    darwin  = @($tutorialMacFileName, $whitelistMacFileName)
}
$allPlatformDocFiles = @(
    $platformDocFiles.windows
    $platformDocFiles.linux
    $platformDocFiles.darwin
)
$configExampleFiles = @("config.example.json", "config.example.linux.json", "config.example.macos.json")
$allDocFiles = $commonDocFiles + $allPlatformDocFiles + $configExampleFiles
foreach ($requiredFile in $commonPackageFiles) {
    $requiredPath = Join-Path $projectRoot $requiredFile
    if (-not (Test-Path -LiteralPath $requiredPath -PathType Leaf)) {
        throw "required release file is missing: $requiredPath"
    }
}
foreach ($requiredFile in $allDocFiles) {
    $requiredPath = Join-Path (Join-Path $projectRoot "docs") $requiredFile
    if (-not (Test-Path -LiteralPath $requiredPath -PathType Leaf)) {
        throw "required release file is missing: $requiredPath"
    }
}

$targets = @(
    [pscustomobject]@{ GOOS = "windows"; GOARCH = "amd64"; Extension = ".zip" },
    [pscustomobject]@{ GOOS = "linux"; GOARCH = "amd64"; Extension = ".tar.gz" },
    [pscustomobject]@{ GOOS = "linux"; GOARCH = "arm64"; Extension = ".tar.gz" },
    [pscustomobject]@{ GOOS = "darwin"; GOARCH = "amd64"; Extension = ".tar.gz" },
    [pscustomobject]@{ GOOS = "darwin"; GOARCH = "arm64"; Extension = ".tar.gz" }
)

$tempRoot = Join-Path ([System.IO.Path]::GetTempPath()) ("codex-feishu-bridge-release-" + [guid]::NewGuid().ToString("N"))
$previousGOOS = $env:GOOS
$previousGOARCH = $env:GOARCH
$previousCGOEnabled = $env:CGO_ENABLED
$previousCodexIntegration = $env:CODEX_INTEGRATION
$outputParent = Split-Path -Parent $outputRoot
$stagingRoot = Join-Path $outputParent (".codex-feishu-bridge-$Version-staging-" + [guid]::NewGuid().ToString("N"))

Push-Location $projectRoot
try {
    if (Test-Path -LiteralPath $outputRoot) {
        if (-not (Test-Path -LiteralPath $outputRoot -PathType Container)) {
            throw "release output path is not a directory: $outputRoot"
        }
        if (@(Get-ChildItem -LiteralPath $outputRoot -Force).Count -ne 0) {
            throw "release output directory must be empty: $outputRoot"
        }
    }

    if (-not $SkipChecks) {
        $env:GOOS = $null
        $env:GOARCH = $null
        $env:CGO_ENABLED = $null
        Invoke-Tool -FilePath $goCommand -Arguments @("test", "./...")
        Invoke-Tool -FilePath $goCommand -Arguments @("vet", "./...")
        $workerDependencies = @(& $goCommand list -deps ./cmd/bridge)
        if ($LASTEXITCODE -ne 0) {
            throw "go list -deps ./cmd/bridge exited with code $LASTEXITCODE"
        }
        if (@($workerDependencies | Where-Object { $_ -match "(^|/)internal/feishu$" -or $_ -match "larksuite" }).Count -ne 0) {
            throw "worker dependency graph contains Feishu packages"
        }
        $gatewayDependencies = @(& $goCommand list -deps ./cmd/gateway)
        if ($LASTEXITCODE -ne 0) {
            throw "go list -deps ./cmd/gateway exited with code $LASTEXITCODE"
        }
        if (@($gatewayDependencies | Where-Object { $_ -match "(^|/)internal/(bridge|codex|config|store)($|/)" }).Count -ne 0) {
            throw "gateway dependency graph contains worker-only packages"
        }
        try {
            $env:CODEX_INTEGRATION = "1"
            Invoke-Tool -FilePath $goCommand -Arguments @("test", "./internal/codex", "-run", "^Test(RealAppServerInitialize|InstalledAppServerSchemaContract)$", "-count=1")
        }
        finally {
            $env:CODEX_INTEGRATION = $previousCodexIntegration
        }
    }

    New-Item -ItemType Directory -Force -Path $outputParent | Out-Null
    New-Item -ItemType Directory -Path $stagingRoot | Out-Null
    New-Item -ItemType Directory -Force -Path $tempRoot | Out-Null
    $archiveTool = Join-Path $tempRoot "release-archive.exe"
    $env:GOOS = $null
    $env:GOARCH = $null
    $env:CGO_ENABLED = "0"
    Invoke-Tool -FilePath $goCommand -Arguments @("build", "-trimpath", "-o", $archiveTool, "./cmd/release-archive")
    $hashLines = New-Object System.Collections.Generic.List[string]

    foreach ($target in $targets) {
        $packageName = "codex-feishu-bridge-$Version-$($target.GOOS)-$($target.GOARCH)"
        $packageDir = Join-Path $tempRoot $packageName
        New-Item -ItemType Directory -Force -Path $packageDir | Out-Null

        $binaryExtension = if ($target.GOOS -eq "windows") { ".exe" } else { "" }
        $binaries = @(
            @{ Name = "codex-feishu-gateway$binaryExtension"; Package = "./cmd/gateway"; Product = "codex-feishu-gateway" },
            @{ Name = "codex-feishu-worker$binaryExtension"; Package = "./cmd/bridge"; Product = "codex-feishu-worker" }
        )
        $env:CGO_ENABLED = "0"
        $env:GOOS = $target.GOOS
        $env:GOARCH = $target.GOARCH

        foreach ($binary in $binaries) {
            $binaryPath = Join-Path $packageDir $binary.Name
            $buildArguments = @(
                "build",
                "-trimpath",
                "-ldflags", "-s -w -X main.version=$Version",
                "-o", $binaryPath,
                $binary.Package
            )
            if ($UseGarble) {
                Invoke-Tool -FilePath $garbleCommand -Arguments (@("-literals", "-seed=random") + $buildArguments)
            } else {
                Invoke-Tool -FilePath $goCommand -Arguments $buildArguments
            }
            Invoke-Tool -FilePath $archiveTool -Arguments @(
                "-inspect-binary", $binaryPath,
                "-goos", $target.GOOS,
                "-goarch", $target.GOARCH
            )
        }

        foreach ($file in $commonPackageFiles) {
            Copy-Item -LiteralPath (Join-Path $projectRoot $file) -Destination $packageDir -Force
        }
        $packageDocsDir = Join-Path $packageDir "docs"
        New-Item -ItemType Directory -Force -Path $packageDocsDir | Out-Null
        foreach ($file in $allDocFiles) {
            Copy-Item -LiteralPath (Join-Path (Join-Path $projectRoot "docs") $file) -Destination $packageDocsDir -Force
        }
        if ($target.GOOS -eq "windows") {
            $windowsFiles = @(
                @{ Source = "docs/config.example.json"; Destination = "worker.example.json" },
                @{ Source = "deploy/windows/install-windows.ps1"; Destination = "install-windows.ps1" }
            )
            foreach ($file in $windowsFiles) {
                $sourcePath = Join-Path $projectRoot $file.Source
                if (-not (Test-Path -LiteralPath $sourcePath -PathType Leaf)) {
                    throw "required Windows release file is missing: $sourcePath"
                }
                Copy-Item -LiteralPath $sourcePath -Destination (Join-Path $packageDir $file.Destination) -Force
            }
        } elseif ($target.GOOS -eq "linux") {
            $linuxFiles = @(
                @{ Source = "docs/config.example.linux.json"; Destination = "worker.example.json" },
                @{ Source = "deploy/systemd/codex-feishu-worker.service"; Destination = "codex-feishu-worker.service" },
                @{ Source = "deploy/systemd/codex-feishu-gateway.service"; Destination = "codex-feishu-gateway.service" },
                @{ Source = "deploy/systemd/install-linux.sh"; Destination = "install-linux.sh" }
            )
            foreach ($file in $linuxFiles) {
                $sourcePath = Join-Path $projectRoot $file.Source
                if (-not (Test-Path -LiteralPath $sourcePath -PathType Leaf)) {
                    throw "required Linux release file is missing: $sourcePath"
                }
                Copy-Item -LiteralPath $sourcePath -Destination (Join-Path $packageDir $file.Destination) -Force
            }
        } elseif ($target.GOOS -eq "darwin") {
            $macFiles = @(
                @{ Source = "docs/config.example.macos.json"; Destination = "worker.example.json" },
                @{ Source = "deploy/launchd/install-macos.sh"; Destination = "install-macos.sh" },
                @{ Source = "deploy/launchd/com.cinlan.codex-feishu-worker.plist"; Destination = "com.cinlan.codex-feishu-worker.plist" },
                @{ Source = "deploy/launchd/com.cinlan.codex-feishu-gateway.plist"; Destination = "com.cinlan.codex-feishu-gateway.plist" }
            )
            foreach ($file in $macFiles) {
                $sourcePath = Join-Path $projectRoot $file.Source
                if (-not (Test-Path -LiteralPath $sourcePath -PathType Leaf)) {
                    throw "required macOS release file is missing: $sourcePath"
                }
                Copy-Item -LiteralPath $sourcePath -Destination (Join-Path $packageDir $file.Destination) -Force
            }
        } else {
            throw "unsupported release target: $($target.GOOS)/$($target.GOARCH)"
        }

        Assert-PackageContents `
            -PackageDir $packageDir `
            -BinaryNames @($binaries.Name) `
            -TargetOS $target.GOOS `
            -ExpectedVersion $Version `
            -ProjectRoot $projectRoot `
            -DocFiles $allDocFiles
        if ($target.GOOS -eq "windows" -and $env:OS -eq "Windows_NT") {
            foreach ($binary in $binaries) {
                Assert-NativeVersion -BinaryPath (Join-Path $packageDir $binary.Name) -ExpectedVersion $Version -ProductName $binary.Product
            }
        }

        $archiveName = $packageName + $target.Extension
        $archivePath = Join-Path $stagingRoot $archiveName
        Invoke-Tool -FilePath $archiveTool -Arguments @("-source", $packageDir, "-output", $archivePath, "-root", $packageName)

        $archiveValidationRoot = Join-Path $tempRoot ("verify-$($target.GOOS)-$($target.GOARCH)")
        New-Item -ItemType Directory -Force -Path $archiveValidationRoot | Out-Null
        if ($target.Extension -eq ".zip") {
            Expand-Archive -LiteralPath $archivePath -DestinationPath $archiveValidationRoot
        } else {
            Invoke-Tool -FilePath $tarCommand -Arguments @("-xzf", $archivePath, "-C", $archiveValidationRoot)
        }
        $archiveEntries = @(Get-ChildItem -LiteralPath $archiveValidationRoot -Force)
        if ($archiveEntries.Count -ne 1 -or -not $archiveEntries[0].PSIsContainer -or $archiveEntries[0].Name -ne $packageName) {
            throw "archive must contain exactly one top-level directory named $packageName"
        }
        $extractedPackageDir = $archiveEntries[0].FullName
        Assert-PackageContents `
            -PackageDir $extractedPackageDir `
            -BinaryNames @($binaries.Name) `
            -TargetOS $target.GOOS `
            -ExpectedVersion $Version `
            -ProjectRoot $projectRoot `
            -DocFiles $allDocFiles
        Assert-DirectoryMatches -Expected $packageDir -Actual $extractedPackageDir

        $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $archivePath).Hash.ToLowerInvariant()
        $hashLines.Add("$hash  $archiveName")
        Write-Output "$archiveName`nSHA256 $hash"
    }

    $checksumPath = Join-Path $stagingRoot "SHA256SUMS"
    Set-Content -LiteralPath $checksumPath -Value $hashLines -Encoding ascii
    $writtenHashLines = @(Get-Content -LiteralPath $checksumPath)
    if ($writtenHashLines.Count -ne $targets.Count) {
        throw "SHA256SUMS contains $($writtenHashLines.Count) entries, expected $($targets.Count)"
    }
    foreach ($target in $targets) {
        $archiveName = "codex-feishu-bridge-$Version-$($target.GOOS)-$($target.GOARCH)$($target.Extension)"
        if (@($writtenHashLines | Where-Object { $_ -match "^[0-9a-f]{64}  $([regex]::Escape($archiveName))$" }).Count -ne 1) {
            throw "SHA256SUMS does not contain exactly one valid entry for $archiveName"
        }
    }

    if (Test-Path -LiteralPath $outputRoot) {
        Remove-Item -LiteralPath $outputRoot -Force
    }
    Move-Item -LiteralPath $stagingRoot -Destination $outputRoot
    foreach ($target in $targets) {
        $archiveName = "codex-feishu-bridge-$Version-$($target.GOOS)-$($target.GOARCH)$($target.Extension)"
        Write-Output (Join-Path $outputRoot $archiveName)
    }
    Write-Output (Join-Path $outputRoot "SHA256SUMS")
}
finally {
    $env:GOOS = $previousGOOS
    $env:GOARCH = $previousGOARCH
    $env:CGO_ENABLED = $previousCGOEnabled
    $env:CODEX_INTEGRATION = $previousCodexIntegration
    Pop-Location
    foreach ($cleanupPath in @($stagingRoot, $tempRoot)) {
        try {
            if (Test-Path -LiteralPath $cleanupPath) {
                Remove-Item -LiteralPath $cleanupPath -Recurse -Force
            }
        }
        catch {
            Write-Warning "failed to clean release path $cleanupPath`: $($_.Exception.Message)"
        }
    }
}
