# 安装 mad 到用户目录，并把该目录写进用户 Path。不改系统 Path。
# 由 releases/latest 上的这份脚本执行。MAD_INSTALL_SKIP=1 时只加载函数，供测试调用。
$ErrorActionPreference = "Stop"
$MadRepo = "xuxinzhi007/Multi-Agent-Desktop"

function Get-MadWindowsAssetName {
    $arch = $env:PROCESSOR_ARCHITECTURE
    if ($arch -eq "AMD64") {
        return "mad_windows_amd64.exe"
    }
    return $null
}

function Merge-MadUserPath([string]$current, [string]$dir) {
    $norm = $dir.TrimEnd('\', '/')
    if ([string]::IsNullOrEmpty($current)) {
        return $norm
    }
    foreach ($p in ($current.Split(';') | Where-Object { $_ -ne '' })) {
        if ($p.TrimEnd('\', '/') -ieq $norm) {
            return $current
        }
    }
    return ($current.TrimEnd(';') + ';' + $norm)
}

function Install-Mad {
    $asset = Get-MadWindowsAssetName
    if (-not $asset) {
        Write-Error "不支持这个系统：windows/$env:PROCESSOR_ARCHITECTURE"
        exit 1
    }
    $headers = @{
        "User-Agent" = "mad-install"
        "Accept"     = "application/vnd.github+json"
    }
    $rel = Invoke-RestMethod -Headers $headers -Uri "https://api.github.com/repos/$MadRepo/releases/latest"
    $file = $rel.assets | Where-Object { $_.name -eq $asset } | Select-Object -First 1
    $sums = $rel.assets | Where-Object { $_.name -eq "checksums.txt" } | Select-Object -First 1
    if (-not $file -or -not $sums) {
        Write-Error "这个版本没有 $asset，没有安装。"
        exit 1
    }
    $tmp = Join-Path ([System.IO.Path]::GetTempPath()) $asset
    Invoke-WebRequest -Headers @{ "User-Agent" = "mad-install" } -Uri $file.browser_download_url -OutFile $tmp -UseBasicParsing
    $sumFile = Join-Path ([System.IO.Path]::GetTempPath()) "mad-checksums.txt"
    Invoke-WebRequest -Headers @{ "User-Agent" = "mad-install" } -Uri $sums.browser_download_url -OutFile $sumFile -UseBasicParsing
    $want = $null
    foreach ($line in Get-Content -LiteralPath $sumFile) {
        $parts = $line -split '\s+'
        if ($parts.Length -ge 2 -and $parts[-1].TrimStart('*') -eq $asset) {
            $want = $parts[0].ToLower()
        }
    }
    $got = (Get-FileHash -Algorithm SHA256 -LiteralPath $tmp).Hash.ToLower()
    if (-not $want -or $got -ne $want) {
        Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
        Write-Error "校验和不对，没有安装。"
        exit 1
    }
    $destDir = Join-Path $env:LOCALAPPDATA "mad"
    New-Item -ItemType Directory -Force -Path $destDir | Out-Null
    $dest = Join-Path $destDir "mad.exe"
    Move-Item -LiteralPath $tmp -Destination $dest -Force
    $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
    $merged = Merge-MadUserPath $userPath $destDir
    if ($merged -ne $userPath) {
        [Environment]::SetEnvironmentVariable("Path", $merged, "User")
    }
    Write-Host "mad $($rel.tag_name)"
    Write-Host "新开一个终端，输入 mad"
}

if ($env:MAD_INSTALL_SKIP -ne "1") {
    Install-Mad
}
