<#
.SYNOPSIS
    发版门禁：版本号三处一致 + 全仓 build/vet/test + 文档表格 + tgsearch 契约基线。

.DESCRIPTION
    四道门，任一不过即非 0 退出（CI 与 TM-05 的发布流程直接看退出码）：

      1. 版本一致：internal/version/version.go 的 const Version 必须同时出现在
         README.md（当前版本行）、CHANGELOG.md（最新一节标题）、docs/SKILL.md（成品行的当前版本）；
      2. go build ./... + go vet ./...；
      3. go test ./... -count=1；
      4. schemacheck -check-docs（状态码/readMode/必填字段与文档表格一致）
         与 -check-contract（tgsearch flag 名 + JSON 字段名 + 搜索正文键集与 internal/contract/baseline.json 一致）。

    「契约有意变更」时的正确姿势：改代码 → `go run ./cmd/schemacheck -write-contract` 重写基线 →
    在同一次 commit 里带上 baseline.json 与契约登记稿，然后才跑本脚本。

.PARAMETER SkipTests
    跳过 go test（只跑版本 + vet + 两个 check；临时自查用，发版不许带）。

.EXAMPLE
    pwsh -File scripts\release-check.ps1
#>
[CmdletBinding()]
param(
    [switch]$SkipTests,
    [string]$GoRoot = ""
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$ProjectRoot = Split-Path -Parent $PSScriptRoot
Set-Location $ProjectRoot

function Write-Step([string]$Text) { Write-Host "==> $Text" -ForegroundColor Cyan }
function Write-Ok([string]$Text) { Write-Host "[OK] $Text" -ForegroundColor Green }
function Fail([string]$Text) {
    Write-Host "[FAIL] $Text" -ForegroundColor Red
    exit 1
}

# --- Go 工具链 --------------------------------------------------------------
Write-Step '定位 Go 工具链'
$candidates = @()
if ($GoRoot) { $candidates += $GoRoot }
if ($env:GOROOT) { $candidates += $env:GOROOT }
$candidates += 'D:\tools\_toolchain\go-1.26.12'
$foundRoot = $null
foreach ($cand in $candidates) {
    if ($cand -and (Test-Path (Join-Path $cand 'bin\go.exe'))) { $foundRoot = $cand; break }
}
if (-not $foundRoot) {
    $goCmd = Get-Command go -ErrorAction SilentlyContinue
    if ($goCmd) { $foundRoot = Split-Path -Parent (Split-Path -Parent $goCmd.Source) }
}
if (-not $foundRoot) { Fail '没找到 Go 工具链（用 -GoRoot 指定）' }
$env:GOROOT = $foundRoot
$env:PATH = "$(Join-Path $foundRoot 'bin');$env:PATH"
$env:GOTOOLCHAIN = 'local'
$go = Join-Path $foundRoot 'bin\go.exe'
Write-Ok "GOROOT = $foundRoot"

# --- 1. 版本三处一致 --------------------------------------------------------
Write-Step '版本号一致性（version.go / README / CHANGELOG / docs/SKILL.md）'
$versionSrc = Get-Content -LiteralPath (Join-Path $ProjectRoot 'internal\version\version.go') -Raw
if ($versionSrc -notmatch 'const\s+Version\s*=\s*"([0-9]+\.[0-9]+\.[0-9]+)"') {
    Fail 'internal/version/version.go 里没找到 const Version = "x.y.z"'
}
$ver = $Matches[1]
$checks = @(
    @{ Name = 'README.md 当前版本行'; Path = 'README.md'; Pattern = '当前版本：\*\*v([0-9]+\.[0-9]+\.[0-9]+)\*\*' },
    @{ Name = 'CHANGELOG.md 最新一节'; Path = 'CHANGELOG.md'; Pattern = '##\s+v([0-9]+\.[0-9]+\.[0-9]+)' },
    @{ Name = 'docs/SKILL.md 成品行'; Path = 'docs\SKILL.md'; Pattern = '当前 `v([0-9]+\.[0-9]+\.[0-9]+)`' }
)
$bad = @()
foreach ($c in $checks) {
    $p = Join-Path $ProjectRoot $c.Path
    if (-not (Test-Path -LiteralPath $p)) { $bad += "$($c.Name)：文件不存在"; continue }
    $text = Get-Content -LiteralPath $p -Raw
    if ($text -notmatch $c.Pattern) { $bad += "$($c.Name)：没匹配到版本串"; continue }
    if ($Matches[1] -ne $ver) { $bad += "$($c.Name)：写的是 v$($Matches[1])，version.go 是 v$ver" }
}
if ($bad.Count -gt 0) { Fail ("版本不一致：`n  " + ($bad -join "`n  ")) }
Write-Ok "版本 v$ver 四处一致"

# --- 2. build / vet ---------------------------------------------------------
Write-Step 'go build ./... + go vet ./...'
& $go build ./...
if ($LASTEXITCODE -ne 0) { Fail "go build 失败 rc=$LASTEXITCODE" }
& $go vet ./...
if ($LASTEXITCODE -ne 0) { Fail "go vet 失败 rc=$LASTEXITCODE" }
Write-Ok 'build / vet 通过'

# --- 3. 测试 ----------------------------------------------------------------
if ($SkipTests) {
    Write-Host '[跳过] go test（-SkipTests，发版不许带）' -ForegroundColor Yellow
} else {
    Write-Step 'go test ./... -count=1'
    & $go test ./... -count=1
    if ($LASTEXITCODE -ne 0) { Fail "go test 失败 rc=$LASTEXITCODE" }
    Write-Ok '全部测试通过'
}

# --- 4. 文档表格 + 契约基线 -------------------------------------------------
Write-Step 'schemacheck -check-docs'
& $go run ./cmd/schemacheck -check-docs
if ($LASTEXITCODE -ne 0) { Fail "文档表格与代码定义不一致 rc=$LASTEXITCODE" }
Write-Ok '文档表格一致'

Write-Step 'schemacheck -check-contract'
& $go run ./cmd/schemacheck -check-contract
if ($LASTEXITCODE -ne 0) { Fail "tgsearch 契约与基线不一致 rc=$LASTEXITCODE" }
Write-Ok '契约基线一致'

Write-Host ''
Write-Host "发版门禁通过：v$ver（build/vet/test/文档/契约 全绿）" -ForegroundColor Cyan
exit 0
