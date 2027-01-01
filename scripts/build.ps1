<#
.SYNOPSIS
    一条命令从源码构建 Telegram 下载器（Windows），可选构建完直接启动。

.DESCRIPTION
    这个脚本把「新机器 clone 下来照着 README 就能出 exe」需要的东西集中在一处：

      1. 定位 Go 工具链（优先 $env:GOROOT，其次 PATH 里的 go，最后是本机常用路径）；
      2. 把 Go 与 %USERPROFILE%\go\bin 补进 PATH（wails3 装在这里）；
      3. 缺 wails3 时按 go.mod 的版本自动安装（v3.1.0）；
      4. 调 wails3 task build：它会自己 npm install、生成绑定与图标、编出 exe；
      5. 打印产物路径、体积与 SHA-256（发版核对用）。

    依赖：Go 1.26+、Node.js 20+（含 npm）。ffmpeg 不是必需项——本客户端只做下载
    与直传播放，不做转码。

.PARAMETER Check
    只做环境自检并打印版本，不构建。

.PARAMETER Gate
    构建前先跑发版门禁 `scripts\release-check.ps1`（版本一致 + build/vet/test + 文档表格 + 契约基线），
    任何一项不过就不构建。发版必带，日常调试可不带。

.PARAMETER Run
    构建完直接启动 exe。

.PARAMETER GoRoot
    指定 Go 根目录（默认 D:\tools\_toolchain\go-1.26.12，找不到再退回 PATH 里的 go）。

.EXAMPLE
    powershell -NoProfile -ExecutionPolicy Bypass -File scripts\build.ps1

.EXAMPLE
    powershell -NoProfile -ExecutionPolicy Bypass -File scripts\build.ps1 -Check
#>
[CmdletBinding()]
param(
    [switch]$Check,
    [switch]$Gate,
    [switch]$Run,
    [string]$GoRoot = ""
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$ProjectRoot = Split-Path -Parent $PSScriptRoot
Set-Location $ProjectRoot

function Write-Step([string]$Text) {
    Write-Host "==> $Text" -ForegroundColor Cyan
}

function Write-Ok([string]$Text) {
    Write-Host "[OK] $Text" -ForegroundColor Green
}

function Write-Warn2([string]$Text) {
    Write-Host "[提示] $Text" -ForegroundColor Yellow
}

# --- 1. Go 工具链 -----------------------------------------------------------
Write-Step '定位 Go 工具链'
$candidates = @()
if ($GoRoot) { $candidates += $GoRoot }
if ($env:GOROOT) { $candidates += $env:GOROOT }
$candidates += 'D:\tools\_toolchain\go-1.26.12'

$foundRoot = $null
foreach ($cand in $candidates) {
    if ($cand -and (Test-Path (Join-Path $cand 'bin\go.exe'))) {
        $foundRoot = $cand
        break
    }
}
if (-not $foundRoot) {
    $goCmd = Get-Command go -ErrorAction SilentlyContinue
    if ($goCmd) {
        $foundRoot = Split-Path -Parent (Split-Path -Parent $goCmd.Source)
    }
}
if (-not $foundRoot) {
    throw ' 没找到 Go。请安装 Go 1.26+，或用 -GoRoot 指定装在哪。'
}

$GoBin = Join-Path $foundRoot 'bin'
$UserBin = Join-Path $env:USERPROFILE 'go\bin'
$env:GOROOT = $foundRoot
$env:PATH = "$GoBin;$UserBin;$env:PATH"
$env:GOPROXY = if ($env:GOPROXY) { $env:GOPROXY } else { 'https://goproxy.cn,direct' }
$env:GOTOOLCHAIN = 'local'
Write-Ok "GOROOT = $foundRoot"
& (Join-Path $GoBin 'go.exe') version

# --- 2. Node ---------------------------------------------------------------
Write-Step '检查 Node.js'
$node = Get-Command node -ErrorAction SilentlyContinue
if (-not $node) {
    throw ' 没找到 node。前端要用 Vite 构建，请安装 Node.js 20+（https://nodejs.org）。'
}
Write-Ok "node $(& node --version)"

# --- 3. wails3 -------------------------------------------------------------
Write-Step '检查 wails3'
$wails3 = Join-Path $UserBin 'wails3.exe'
if (-not (Test-Path $wails3)) {
    Write-Warn2 '没有 wails3，按 go.mod 里的版本自动安装（v3.1.0）…'
    & (Join-Path $GoBin 'go.exe') install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
    if ($LASTEXITCODE -ne 0) {
        throw ' 装 wails3 失败。可手动执行：go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0'
    }
}
if (-not (Test-Path $wails3)) {
    throw " 装完还是找不到 wails3：$wails3"
}
Write-Ok $wails3

if ($Check) {
    Write-Host ''
    Write-Host '自检结束（-Check 模式，未构建）。' -ForegroundColor Cyan
    return
}

if ($Gate) {
    Write-Step '发版门禁（release-check.ps1）'
    & (Join-Path $PSScriptRoot 'release-check.ps1') -GoRoot $foundRoot
    if ($LASTEXITCODE -ne 0) {
        throw " 发版门禁没通过（rc=$LASTEXITCODE），不构建。"
    }
    Write-Ok '门禁通过'
}

# --- 4. 构建 ---------------------------------------------------------------
Write-Step '构建（wails3 task build：npm install → 生成绑定/图标 → 编 exe）'
& $wails3 task build
# wails3 task build 末尾的 Remove-item *.syso 偶尔让退出码变 1，
# 所以成败以产物时间戳为准，不看退出码。
$exe = Join-Path $ProjectRoot 'bin\telegram-downloader.exe'
if (-not (Test-Path $exe)) {
    throw " 构建失败：没有生成 $exe"
}
$info = Get-Item $exe
Write-Ok "产物：$($info.FullName)"
Write-Host ("     体积：{0:N0} 字节（{1:N1} MB）" -f $info.Length, ($info.Length / 1MB))
Write-Host ("     时间：{0}" -f $info.LastWriteTime)

# --- 5. 校验和 -------------------------------------------------------------
$hash = (Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash.ToLowerInvariant()
Write-Host "     SHA-256：$hash"
$shaFile = "$exe.sha256"
"$hash  telegram-downloader.exe" | Set-Content -LiteralPath $shaFile -Encoding ascii
Write-Ok "校验和已写入 $shaFile"

if ($Run) {
    Write-Step '启动'
    Start-Process -FilePath $exe
    Write-Ok '已启动（窗口标题：Telegram 下载管理器）'
}
