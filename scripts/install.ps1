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

function Get-MadLatestTag([string]$Repo) {
    $req = [System.Net.HttpWebRequest]::Create("https://github.com/$Repo/releases/latest")
    $req.AllowAutoRedirect = $false
    $req.UserAgent = "mad-install"
    $req.Method = "GET"
    $resp = $null
    try {
        $resp = $req.GetResponse()
    } catch [System.Net.WebException] {
        $resp = $_.Exception.Response
    }
    if (-not $resp) {
        return $null
    }
    try {
        $loc = [string]$resp.Headers["Location"]
    } finally {
        $resp.Close()
    }
    if ($loc -match '/releases/tag/(v[^/?#]+)') {
        return $Matches[1]
    }
    return $null
}

function Install-Mad {
    $asset = Get-MadWindowsAssetName
    if (-not $asset) {
        Write-Error "不支持这个系统：windows/$env:PROCESSOR_ARCHITECTURE"
        exit 1
    }
    $tag = Get-MadLatestTag $MadRepo
    if (-not $tag) {
        Write-Error "没有取到最新版本，没有安装。"
        exit 1
    }
    $base = "https://github.com/$MadRepo/releases/download/$tag"
    $headers = @{ "User-Agent" = "mad-install" }
    $tmp = Join-Path ([System.IO.Path]::GetTempPath()) $asset
    $sumFile = Join-Path ([System.IO.Path]::GetTempPath()) "mad-checksums.txt"
    try {
        Invoke-WebRequest -Headers $headers -Uri "$base/$asset" -OutFile $tmp -UseBasicParsing
        Invoke-WebRequest -Headers $headers -Uri "$base/checksums.txt" -OutFile $sumFile -UseBasicParsing
    } catch {
        Remove-Item -LiteralPath $tmp, $sumFile -Force -ErrorAction SilentlyContinue
        Write-Error "这个版本没有 $asset，没有安装。"
        exit 1
    }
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
    Write-Host "mad $tag"
    $seen = $false
    foreach ($p in ($env:Path -split ';')) {
        if ($p.TrimEnd('\', '/') -ieq $destDir.TrimEnd('\', '/')) {
            $seen = $true
        }
    }
    if ($seen) {
        Write-Host "输入 mad"
    } else {
        Write-Host "新开一个终端，输入 mad"
    }
}

if ($env:MAD_INSTALL_SKIP -ne "1") {
    Install-Mad
}
