# hbots Windows installer (compatible with PowerShell 5.1+ and PowerShell 7+)
# Usage:
#   irm https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.ps1 | iex
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.ps1))) -Version v0.1.0
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.ps1))) -RC
# Notes:
#   When -BaseUrl or HBOTS_BASE_URL is set, files are downloaded from <base-url>/<tag>/<filename>.
#   When the version is "latest", the first non-empty line of <base-url>/latest is used as the
#   version tag (for example v0.1.0).
#   When -RC or -Version rc is used, hbots_rc_windows_<arch>.zip is downloaded from <base-url>/rc
#   or GitHub release tag "rc".
# This file must stay pure ASCII and have no BOM (Windows PowerShell 5.1 decodes BOM-less
# files with the system ANSI code page).

[CmdletBinding()]
param(
    [string]$Version = '',
    [switch]$RC,
    [string]$InstallDir = '',
    [string]$Repo = '',
    [string]$BaseUrl = '',
    [switch]$Help
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

if ($Help) {
    Write-Host @'
hbots installer (Windows PowerShell)

Usage:
  .\install.ps1 [-Version <vX.Y.Z|latest|rc>] [-RC] [-InstallDir <dir>] [-Repo <owner/repo>] [-BaseUrl <url>]
  irm <url>/install.ps1 | iex

Parameters:
  -Version     Version to install (0.1.0, v0.1.0, and rc all work; env HBOTS_VERSION; default: latest)
  -RC          Install the latest rolling rc pre-release (equivalent to -Version rc)
  -InstallDir  Install directory (env HBOTS_INSTALL_DIR; default: $env:LOCALAPPDATA\hbots\bin)
  -Repo        GitHub repository (env HBOTS_REPO; default: SongZihuan/hbots)
  -BaseUrl     Download base URL (env HBOTS_BASE_URL; for mirrors or offline tests)
               When set, files are downloaded from <base-url>/<tag>/<filename>;
               for "latest", the first line of <base-url>/latest is used as the tag;
               for "rc", hbots_rc_windows_<arch>.zip is downloaded from <base-url>/rc
  -Help        Show this help and exit
'@
    return
}

if ($PSVersionTable.PSVersion.Major -lt 6) {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
}

function Invoke-HttpDownload {
    param([Parameter(Mandatory = $true)][string]$Uri, [Parameter(Mandatory = $true)][string]$OutFile)
    $params = @{ Uri = $Uri; OutFile = $OutFile }
    if ($PSVersionTable.PSVersion.Major -lt 6) { $params['UseBasicParsing'] = $true }
    try {
        Invoke-WebRequest @params | Out-Null
    } catch {
        throw "Download failed: ${Uri} ($($_.Exception.Message))"
    }
}

function Get-WindowsArch {
    $rawArch = $env:PROCESSOR_ARCHITEW6432
    if ([string]::IsNullOrWhiteSpace($rawArch)) { $rawArch = $env:PROCESSOR_ARCHITECTURE }
    if ([string]::IsNullOrWhiteSpace($rawArch)) { throw 'Unable to detect the CPU architecture of this system' }
    switch ($rawArch.ToUpperInvariant()) {
        'AMD64' { return 'amd64' }
        'X64'   { return 'amd64' }
        'ARM64' { return 'arm64' }
        default { throw "Unsupported CPU architecture: ${rawArch} (only amd64 / arm64 are supported)" }
    }
}

function Resolve-LatestTag {
    param([Parameter(Mandatory = $true)][string]$RepoName, [string]$RootUrl, [Parameter(Mandatory = $true)][string]$TempDir)
    if (-not [string]::IsNullOrWhiteSpace($RootUrl)) {
        $latestFile = Join-Path $TempDir 'latest'
        Invoke-HttpDownload -Uri "$RootUrl/latest" -OutFile $latestFile
        foreach ($line in (Get-Content -LiteralPath $latestFile -ErrorAction Stop)) {
            $trimmed = $line.Trim()
            if (-not [string]::IsNullOrWhiteSpace($trimmed)) { return $trimmed }
        }
        throw "Unable to parse a valid version from ${RootUrl}/latest"
    }

    try {
        $req = [System.Net.HttpWebRequest]::Create("https://github.com/$RepoName/releases/latest")
        $req.AllowAutoRedirect = $false
        $req.Method = 'GET'
        $req.UserAgent = 'hbots-installer'
        $resp = $null
        try { $resp = $req.GetResponse() } catch [System.Net.WebException] { $resp = $_.Exception.Response }
        if ($null -ne $resp) {
            try {
                $location = $resp.Headers['Location']
                if ($location -and $location -match '/releases/tag/([^/?#]+)') { return $Matches[1].Trim() }
            } finally {
                $resp.Close()
            }
        }
    } catch {
        # If redirect parsing fails, fall back to the GitHub API
    }

    $params = @{
        Uri     = "https://api.github.com/repos/$RepoName/releases/latest"
        Headers = @{ 'Accept' = 'application/vnd.github+json'; 'User-Agent' = 'hbots-installer' }
    }
    if ($PSVersionTable.PSVersion.Major -lt 6) { $params['UseBasicParsing'] = $true }
    try {
        $release = Invoke-RestMethod @params
        if ($release -and -not [string]::IsNullOrWhiteSpace($release.tag_name)) { return $release.tag_name.Trim() }
    } catch {
        throw "Unable to resolve the latest release of ${RepoName} ($($_.Exception.Message)); check your network or specify -Version"
    }
    throw "Unable to resolve the latest release of ${RepoName}; check your network or specify -Version"
}

function Normalize-Version {
    param([Parameter(Mandatory = $true)][string]$InputVersion)
    $trimmed = $InputVersion.Trim()
    $ver = if ($trimmed.StartsWith('v')) { $trimmed.Substring(1) } else { $trimmed }
    if ([string]::IsNullOrWhiteSpace($ver)) { throw 'Version must not be empty' }
    if ($ver -match '[/\\]|\.\.|\s') { throw "Invalid version: ${InputVersion}" }
    return $ver
}

function Assert-Sha256Checksum {
    param(
        [Parameter(Mandatory = $true)][string]$ChecksumsPath,
        [Parameter(Mandatory = $true)][string]$FileName,
        [Parameter(Mandatory = $true)][string]$ArchivePath
    )
    $expected = $null
    foreach ($line in (Get-Content -LiteralPath $ChecksumsPath -ErrorAction Stop)) {
        $trimmed = $line.Trim()
        if ([string]::IsNullOrWhiteSpace($trimmed)) { continue }
        $parts = $trimmed -split '\s+', 2
        if ($parts.Count -lt 2) { continue }
        $candidateFile = $parts[1].Trim()
        if ($candidateFile.StartsWith('*')) { $candidateFile = $candidateFile.Substring(1) }
        if ($candidateFile -ceq $FileName) { $expected = $parts[0].ToLowerInvariant(); break }
    }
    if ([string]::IsNullOrWhiteSpace($expected)) { throw "No entry for ${FileName} found in checksums.txt" }
    if ($expected -notmatch '^[0-9a-f]{64}$') { throw "Invalid checksum format for ${FileName} in checksums.txt: ${expected}" }
    $actual = (Get-FileHash -LiteralPath $ArchivePath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actual -ne $expected) { throw "SHA256 mismatch (${FileName}): expected ${expected}, got ${actual}" }
}

function Test-DirInPath {
    param([string]$PathValue, [Parameter(Mandatory = $true)][string]$TargetDir)
    if ([string]::IsNullOrWhiteSpace($PathValue)) { return $false }
    $normalizedTarget = $TargetDir.TrimEnd('\', '/')
    foreach ($entry in ($PathValue -split ';')) {
        if ($entry.Trim().TrimEnd('\', '/') -ieq $normalizedTarget) { return $true }
    }
    return $false
}

if ($RC) {
    if (-not [string]::IsNullOrWhiteSpace($Version) -and ($Version.Trim() -ine 'rc')) {
        throw "Parameter -RC cannot be used together with -Version $Version"
    }
    $Version = 'rc'
}
if ([string]::IsNullOrWhiteSpace($Version)) {
    $Version = if (-not [string]::IsNullOrWhiteSpace($env:HBOTS_VERSION)) { $env:HBOTS_VERSION } else { 'latest' }
}
if ([string]::IsNullOrWhiteSpace($InstallDir)) {
    if (-not [string]::IsNullOrWhiteSpace($env:HBOTS_INSTALL_DIR)) {
        $InstallDir = $env:HBOTS_INSTALL_DIR
    } elseif (-not [string]::IsNullOrWhiteSpace($env:LOCALAPPDATA)) {
        $InstallDir = Join-Path $env:LOCALAPPDATA 'hbots\bin'
    } else {
        throw 'Unable to determine the default install directory (LOCALAPPDATA is not set); specify -InstallDir or HBOTS_INSTALL_DIR'
    }
}
if ([string]::IsNullOrWhiteSpace($Repo)) {
    $Repo = if (-not [string]::IsNullOrWhiteSpace($env:HBOTS_REPO)) { $env:HBOTS_REPO } else { 'SongZihuan/hbots' }
}
if ([string]::IsNullOrWhiteSpace($BaseUrl)) {
    $BaseUrl = if (-not [string]::IsNullOrWhiteSpace($env:HBOTS_BASE_URL)) { $env:HBOTS_BASE_URL } else { '' }
}
$BaseUrl = $BaseUrl.TrimEnd('/')

$arch = Get-WindowsArch
$tempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("hbots-install-" + [guid]::NewGuid().ToString('N'))
$stagedPath = $null
$targetPath = $null
$backupPath = $null

try {
    New-Item -ItemType Directory -Path $tempDir -Force | Out-Null
    $versionTrimmed = $Version.Trim()
    if ($versionTrimmed -ieq 'rc') {
        $tag = 'rc'
        $archiveName = "hbots_rc_windows_${arch}.zip"
    } else {
        $rawTag = if ($versionTrimmed -ieq 'latest') { Resolve-LatestTag -RepoName $Repo -RootUrl $BaseUrl -TempDir $tempDir } else { $versionTrimmed }
        $normalizedVer = Normalize-Version -InputVersion $rawTag
        $tag = "v$normalizedVer"
        $archiveName = "hbots_${normalizedVer}_windows_${arch}.zip"
    }
    $downloadRoot = if (-not [string]::IsNullOrWhiteSpace($BaseUrl)) { "$BaseUrl/$tag" } else { "https://github.com/$Repo/releases/download/$tag" }

    $archivePath = Join-Path $tempDir $archiveName
    $checksumsPath = Join-Path $tempDir 'checksums.txt'

    Write-Host "Downloading hbots $tag (windows/$arch)..."
    Invoke-HttpDownload -Uri "$downloadRoot/$archiveName" -OutFile $archivePath
    Invoke-HttpDownload -Uri "$downloadRoot/checksums.txt" -OutFile $checksumsPath

    Write-Host 'Verifying SHA256...'
    Assert-Sha256Checksum -ChecksumsPath $checksumsPath -FileName $archiveName -ArchivePath $archivePath

    $extractDir = Join-Path $tempDir 'extract'
    Expand-Archive -LiteralPath $archivePath -DestinationPath $extractDir -Force
    $extractedExe = Join-Path $extractDir 'hbots.exe'
    if (-not (Test-Path -LiteralPath $extractedExe -PathType Leaf)) { throw 'hbots.exe not found in the archive' }

    if (-not (Test-Path -LiteralPath $InstallDir -PathType Container)) {
        New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    }
    $resolvedInstallDir = (Resolve-Path -LiteralPath $InstallDir).ProviderPath
    $targetPath = Join-Path $resolvedInstallDir 'hbots.exe'
    $stagedPath = Join-Path $resolvedInstallDir (".hbots.exe.tmp." + [guid]::NewGuid().ToString('N'))
    Copy-Item -LiteralPath $extractedExe -Destination $stagedPath -Force
    if (Test-Path -LiteralPath $targetPath -PathType Leaf) {
        $backupPath = Join-Path $resolvedInstallDir (".hbots.exe.bak." + [guid]::NewGuid().ToString('N'))
        try {
            [System.IO.File]::Replace($stagedPath, $targetPath, $backupPath)
            $stagedPath = $null
        } catch {
            if (-not (Test-Path -LiteralPath $targetPath -PathType Leaf) -and (Test-Path -LiteralPath $backupPath -PathType Leaf)) {
                Move-Item -LiteralPath $backupPath -Destination $targetPath -Force -ErrorAction SilentlyContinue
            }
            throw
        }
        if (Test-Path -LiteralPath $backupPath -PathType Leaf) {
            Remove-Item -LiteralPath $backupPath -Force -ErrorAction SilentlyContinue
        }
        $backupPath = $null
    } else {
        Move-Item -LiteralPath $stagedPath -Destination $targetPath -Force
        $stagedPath = $null
    }

    $installedVer = (& $targetPath version 2>&1 | Out-String).Trim()
    if ($LASTEXITCODE -ne 0) { throw "Post-install verification failed: $installedVer" }
    Write-Host "Installed successfully: $targetPath"
    Write-Host "Installed version: $installedVer"

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (-not (Test-DirInPath -PathValue $env:PATH -TargetDir $InstallDir) -and -not (Test-DirInPath -PathValue $userPath -TargetDir $InstallDir)) {
        Write-Host ''
        Write-Host "Note: the install directory $InstallDir is not in PATH."
        Write-Host 'Add it to your user Path (Edit environment variables for your account), or run this in PowerShell:'
        Write-Host '  $current = [Environment]::GetEnvironmentVariable(''Path'', ''User'')'
        Write-Host "  [Environment]::SetEnvironmentVariable('Path', (`$current + ';$InstallDir').TrimStart(';'), 'User')"
    }
} finally {
    if ($stagedPath -and (Test-Path -LiteralPath $stagedPath)) {
        Remove-Item -LiteralPath $stagedPath -Force -ErrorAction SilentlyContinue
    }
    if ($backupPath -and (Test-Path -LiteralPath $backupPath) -and ($targetPath -and (Test-Path -LiteralPath $targetPath -PathType Leaf))) {
        Remove-Item -LiteralPath $backupPath -Force -ErrorAction SilentlyContinue
    }
    if (Test-Path -LiteralPath $tempDir) {
        Remove-Item -LiteralPath $tempDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
