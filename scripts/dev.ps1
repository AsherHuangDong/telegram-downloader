<#
.SYNOPSIS
    一键启动 Telegram Downloader 的 Wails v3 开发模式（前端 HMR + Go 热重载）。

.DESCRIPTION
    本工程把 Go 工具链装在非标准位置（未污染系统 PATH），因此每次启动前必须
    补齐以下环境变量。本脚本把这些设置集中在一处，避免手工设置出错。

    环境变量：
      GOROOT    Go 根目录。默认 D:\tools\_toolchain\go-1.26.12
      PATH      追加 $GOROOT\bin 与 $env:USERPROFILE\go\bin（wails3/task 可执行文件）
      GOPROXY   Go 模块代理，默认 https://goproxy.cn,direct
      GOTOOLCHAIN=local  禁止自动下载工具链，避免版本漂移

.PARAMETER Check
    只做环境自检并打印版本，不启动开发会话。

.PARAMETER Port
    Vite 开发服务器端口，默认 9245（与 build/config.yml 的 Taskfile 保持一致）。

.EXAMPLE
    powershell -NoProfile -ExecutionPolicy Bypass -File scripts\dev.ps1 -Check

.EXAMPLE
    powershell -NoProfile -ExecutionPolicy Bypass -File scripts\dev.ps1
#>
[CmdletBinding()]
param(
    [switch]$Check,
    [int]$Port = 9245
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$ProjectRoot = Split-Path -Parent $PSScriptRoot

# --- Go 工具链定位 ----------------------------------------------------------
$GoRoot = $env:GOROOT
if ([string]::IsNullOrWhiteSpace($GoRoot) -or -not (Test-Path (Join-Path $GoRoot 'bin\go.exe'))) {
    $GoRoot = 'D:\tools\_toolchain\go-1.26.12'
}
if (-not (Test-Path (Join-Path $GoRoot 'bin\go.exe'))) {
    throw "找不到 Go 工具链：$GoRoot`n请确认 Go 已安装，或用 -GoRoot 参数指定正确路径。"
}

$GoBin = Join-Path $GoRoot 'bin'
$UserBin = Join-Path $env:USERPROFILE 'go\bin'

$env:GOROOT = $GoRoot
$env:PATH = "$GoBin;$UserBin;$env:PATH"
$env:GOPROXY = if ($env:GOPROXY) { $env:GOPROXY } else { 'https://goproxy.cn,direct' }
$env:GOTOOLCHAIN = 'local'

# --- 依赖检查 --------------------------------------------------------------
$WailsCli = Join-Path $UserBin 'wails3.exe'
$TaskCli  = Join-Path $UserBin 'task.exe'

Write-Host '=== 环境自检 ===' -ForegroundColor Cyan
Write-Host "项目根目录 : $ProjectRoot"
Write-Host "GOROOT     : $GoRoot"
Write-Host "GOPROXY    : $env:GOPROXY"
Write-Host "GOTOOLCHAIN: $env:GOTOOLCHAIN"

& (Join-Path $GoBin 'go.exe') version
Write-Host ''

foreach ($cli in @($WailsCli, $TaskCli)) {
    if (Test-Path $cli) {
        Write-Host "[OK] $cli" -ForegroundColor Green
    } else {
        Write-Host "[MISS] $cli" -ForegroundColor Red
        switch -Wildcard ($cli) {
            '*wails3.exe' { Write-Host '  安装: go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0' -ForegroundColor Yellow }
            '*task.exe'  { Write-Host '  安装: go install github.com/go-task/task/v3/cmd/task@v3.44.1' -ForegroundColor Yellow }
        }
    }
}

$NodeOk = $null -ne (Get-Command node -ErrorAction SilentlyContinue)
if ($NodeOk) {
    Write-Host "[OK] node $(node --version)" -ForegroundColor Green
} else {
    Write-Host "[MISS] node (required by Vite)" -ForegroundColor Red
}

if ($Check) {
    Write-Host ''
    Write-Host '自检结束（-Check 模式，未启动开发会话）。' -ForegroundColor Cyan
    return
}

# --- 启动开发会话 ----------------------------------------------------------
Set-Location $ProjectRoot

Write-Host ''
Write-Host "=== 启动 Wails v3 开发模式（Vite 端口 $Port）===" -ForegroundColor Cyan
Write-Host "前端开发服务器 : http://localhost:$Port" -ForegroundColor DarkGray
Write-Host "停止方式       : 在本窗口按 Ctrl+C" -ForegroundColor DarkGray
Write-Host ''

& $WailsCli dev -config ./build/config.yml -port $Port
