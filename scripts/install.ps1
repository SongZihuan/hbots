# hbots Windows 一键安装脚本（兼容 PowerShell 5.1+ 与 PowerShell 7+）
# 用法：
#   irm https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.ps1 | iex
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.ps1))) -Version v0.1.0
# 说明：
#   设置 -BaseUrl 或 HBOTS_BASE_URL 后，按 <base-url>/<tag>/<filename> 下载；
#   当版本为 latest 时，读取 <base-url>/latest 首行非空文本作为版本号（如 v0.1.0）。

[CmdletBinding()]
param(
    [string]$Version = '',
    [string]$InstallDir = '',
    [string]$Repo = '',
    [string]$BaseUrl = '',
    [switch]$Help
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

if ($Help) {
    Write-Host @'
hbots 一键安装脚本（Windows PowerShell）

用法：
  .\install.ps1 [-Version <vX.Y.Z|latest>] [-InstallDir <dir>] [-Repo <owner/repo>] [-BaseUrl <url>]
  irm <url>/install.ps1 | iex

参数：
  -Version     指定版本（兼容 0.1.0 / v0.1.0，环境变量 HBOTS_VERSION，默认 latest）
  -InstallDir  安装目录（环境变量 HBOTS_INSTALL_DIR，默认 $env:LOCALAPPDATA\hbots\bin）
  -Repo        GitHub 仓库（环境变量 HBOTS_REPO，默认 SongZihuan/hbots）
  -BaseUrl     下载根地址（环境变量 HBOTS_BASE_URL，用于镜像源或离线测试）
               设置后按 <base-url>/<tag>/<filename> 下载；
               版本为 latest 时读取 <base-url>/latest 首行文本解析标签
  -Help        显示本帮助并退出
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
        throw "下载失败：${Uri}（$($_.Exception.Message)）"
    }
}

function Get-WindowsArch {
    $rawArch = $env:PROCESSOR_ARCHITEW6432
    if ([string]::IsNullOrWhiteSpace($rawArch)) { $rawArch = $env:PROCESSOR_ARCHITECTURE }
    if ([string]::IsNullOrWhiteSpace($rawArch)) { throw '无法探测当前系统 CPU 架构' }
    switch ($rawArch.ToUpperInvariant()) {
        'AMD64' { return 'amd64' }
        'X64'   { return 'amd64' }
        'ARM64' { return 'arm64' }
        default { throw "不支持的 CPU 架构：${rawArch}（仅支持 amd64 / arm64）" }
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
        throw "无法从 ${RootUrl}/latest 解析出有效版本号"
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
        # 重定向解析失败时继续回退到 GitHub API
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
        throw "无法解析 ${RepoName} 的最新 Release 版本（$($_.Exception.Message)），请检查网络或通过 -Version 指定版本"
    }
    throw "无法解析 ${RepoName} 的最新 Release 版本，请检查网络或通过 -Version 指定版本"
}

function Normalize-Version {
    param([Parameter(Mandatory = $true)][string]$InputVersion)
    $trimmed = $InputVersion.Trim()
    $ver = if ($trimmed.StartsWith('v')) { $trimmed.Substring(1) } else { $trimmed }
    if ([string]::IsNullOrWhiteSpace($ver)) { throw '版本号不能为空' }
    if ($ver -match '[/\\]|\.\.|\s') { throw "非法版本号：${InputVersion}" }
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
    if ([string]::IsNullOrWhiteSpace($expected)) { throw "校验文件 checksums.txt 中未找到产物条目：${FileName}" }
    if ($expected -notmatch '^[0-9a-f]{64}$') { throw "checksums.txt 中 ${FileName} 的校验和格式无效：${expected}" }
    $actual = (Get-FileHash -LiteralPath $ArchivePath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actual -ne $expected) { throw "SHA256 校验失败（${FileName}）：期望 ${expected}，实际 ${actual}" }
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

if ([string]::IsNullOrWhiteSpace($Version)) {
    $Version = if (-not [string]::IsNullOrWhiteSpace($env:HBOTS_VERSION)) { $env:HBOTS_VERSION } else { 'latest' }
}
if ([string]::IsNullOrWhiteSpace($InstallDir)) {
    if (-not [string]::IsNullOrWhiteSpace($env:HBOTS_INSTALL_DIR)) {
        $InstallDir = $env:HBOTS_INSTALL_DIR
    } elseif (-not [string]::IsNullOrWhiteSpace($env:LOCALAPPDATA)) {
        $InstallDir = Join-Path $env:LOCALAPPDATA 'hbots\bin'
    } else {
        throw '无法确定默认安装目录（LOCALAPPDATA 未设置），请通过 -InstallDir 或 HBOTS_INSTALL_DIR 指定'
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
    $rawTag = if ($Version -eq 'latest') { Resolve-LatestTag -RepoName $Repo -RootUrl $BaseUrl -TempDir $tempDir } else { $Version }
    $normalizedVer = Normalize-Version -InputVersion $rawTag
    $tag = "v$normalizedVer"
    $archiveName = "hbots_${normalizedVer}_windows_${arch}.zip"
    $downloadRoot = if (-not [string]::IsNullOrWhiteSpace($BaseUrl)) { "$BaseUrl/$tag" } else { "https://github.com/$Repo/releases/download/$tag" }

    $archivePath = Join-Path $tempDir $archiveName
    $checksumsPath = Join-Path $tempDir 'checksums.txt'

    Write-Host "正在下载 hbots $tag（windows/$arch）..."
    Invoke-HttpDownload -Uri "$downloadRoot/$archiveName" -OutFile $archivePath
    Invoke-HttpDownload -Uri "$downloadRoot/checksums.txt" -OutFile $checksumsPath

    Write-Host '正在校验 SHA256...'
    Assert-Sha256Checksum -ChecksumsPath $checksumsPath -FileName $archiveName -ArchivePath $archivePath

    $extractDir = Join-Path $tempDir 'extract'
    Expand-Archive -LiteralPath $archivePath -DestinationPath $extractDir -Force
    $extractedExe = Join-Path $extractDir 'hbots.exe'
    if (-not (Test-Path -LiteralPath $extractedExe -PathType Leaf)) { throw '压缩包中未找到可执行文件 hbots.exe' }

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
    if ($LASTEXITCODE -ne 0) { throw "安装后执行核验失败：$installedVer" }
    Write-Host "安装成功：$targetPath"
    Write-Host "当前版本：$installedVer"

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (-not (Test-DirInPath -PathValue $env:PATH -TargetDir $InstallDir) -and -not (Test-DirInPath -PathValue $userPath -TargetDir $InstallDir)) {
        Write-Host ''
        Write-Host "提示：安装目录 $InstallDir 当前不在 PATH 中。"
        Write-Host '请在「编辑账户的环境变量」中将该目录加入用户 Path，或在 PowerShell 中手动执行：'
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
