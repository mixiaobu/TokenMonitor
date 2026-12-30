# =============================================================================
# build-release.ps1 — TokenMonitor 正式发布构建(任务书 §14)
#
# 用法:
#   powershell -NoProfile -ExecutionPolicy Bypass -File build-release.ps1            # 本机全量(10 步)
#   powershell -NoProfile -ExecutionPolicy Bypass -File build-release.ps1 -CI         # CI:跳本机运行时探测
#   powershell -NoProfile -ExecutionPolicy Bypass -File build-release.ps1 -CI -SkipTests  # CI:再跳 go test/vet
#
# 参数:
#   -CI        GitHub Actions / 非交互模式:跳过 WebView2/NVML 等本机运行时探测;
#              不设置也不覆盖 $env:CC / $env:CGO_ENABLED(尊重调用方已设值;本项目
#              无 cgo 代码,nvml 走 syscall.NewLazyDLL 运行时加载,构建不需要 C 编译器)。
#   -SkipTests 跳过步骤 5/6(go test / go vet);其余步骤照常执行。
#
# 流程(每步检查 $LASTEXITCODE,失败立即停止并报错;可重复运行):
#   1. 工具检查(go / pnpm / wails 存在性与版本)
#   2. 依赖校验(go mod verify、pnpm install --frozen-lockfile)
#   3. 前端类型检查 + 单元测试(pnpm run typecheck / pnpm run test,与 CI 对齐)
#   4. 前端生产构建(pnpm run build)
#   5. Go 测试(go test ./...)(-SkipTests 时跳过)
#   6. go vet ./...(-SkipTests 时跳过)
#   7. 正式 wails build(生产模式,内嵌前端 + Windows 版本资源 + 图标)
#   8. 验证 EXE 文件属性(ProductVersion = wails.json info.productVersion,
#      并与 internal/config/config.go const Version 交叉一致)
#   9. 生成 SHA256(Get-FileHash)
#  10. 输出 release\TokenMonitor.exe + release\SHA256SUMS.txt
#
# 运行依赖(目标机器,如实说明):
#   - Microsoft Edge WebView2 Runtime(Win11 自带;Win10 一般随 Edge 安装;
#     缺失时程序启动会弹友好提示,见 webview2_windows.go)
#   - NVIDIA 驱动(仅 GPU 采集需要,走系统 NVML;无 N 卡时优雅降级)
#   - 其余全部自包含:SQLite 为纯 Go 驱动、前端内嵌、无运行时安装要求
# =============================================================================

param(
    # GitHub Actions / 非交互模式:跳过 WebView2/NVML 等本机运行时探测;
    # 不设置也不覆盖 $env:CC / $env:CGO_ENABLED(尊重调用方已设值)。
    [switch]$CI,
    # 跳过步骤 5/6(go test / go vet);其余步骤(依赖/前端/构建/版本校验/产物)照常执行。
    [switch]$SkipTests
)

# PS 5.1 compat: 'Stop' turns native-command stderr (pnpm/go/wails echo + vite warnings)
# into a NativeCommandError that can abort the call mid-run (seen: step 4 `pnpm run build`
# exiting 1 with zero vite output). The script gates every native step on $LASTEXITCODE and
# uses Fail for explicit errors, so 'Continue' is safe and removes the stderr abort.
$ErrorActionPreference = 'Continue'
$ProjectRoot = $PSScriptRoot

# 期望版本:从 wails.json info.productVersion 读取(构建版本单一来源;
# scripts/set-version.ps1 bump 后本脚本无需改动)。步骤 8 再与
# internal/config/config.go 的 const Version 交叉校验一致性。
$WailsJsonPath = Join-Path $ProjectRoot 'wails.json'
if (-not (Test-Path $WailsJsonPath)) {
    Write-Host "[FAIL] 未找到 wails.json: $WailsJsonPath" -ForegroundColor Red
    exit 1
}
$ExpectedVersion = ((Get-Content $WailsJsonPath -Raw -Encoding UTF8) | ConvertFrom-Json).info.productVersion
if (-not $ExpectedVersion) {
    Write-Host "[FAIL] wails.json info.productVersion 为空" -ForegroundColor Red
    exit 1
}

function Write-Step([string]$msg) {
    Write-Host ""
    Write-Host "==> $msg" -ForegroundColor Cyan
}
function Write-Ok([string]$msg) {
    Write-Host "    [OK] $msg" -ForegroundColor Green
}
function Fail([string]$msg) {
    Write-Host ""
    Write-Host "[FAIL] $msg" -ForegroundColor Red
    exit 1
}

Set-Location $ProjectRoot
Write-Host "TokenMonitor 发布构建 — 项目根: $ProjectRoot" -ForegroundColor White
Write-Host "目标版本: v$ExpectedVersion" -ForegroundColor White

# -----------------------------------------------------------------------------
# 1. 工具检查
# -----------------------------------------------------------------------------
Write-Step "步骤 1/10:工具检查"

$GoExe = 'D:\go\bin\go.exe'
if (-not (Test-Path $GoExe)) {
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if ($cmd) { $GoExe = $cmd.Source } else { Fail "未找到 Go(D:\go\bin\go.exe 或 PATH)" }
}
$goVersion = (& $GoExe version)
if ($LASTEXITCODE -ne 0) { Fail "go version 执行失败" }
Write-Ok $goVersion

$PnpmCmd = 'C:\Users\mixiaobu\AppData\Roaming\npm\pnpm.cmd'
if (-not (Test-Path $PnpmCmd)) {
    $cmd = Get-Command pnpm.cmd -ErrorAction SilentlyContinue
    if ($cmd) { $PnpmCmd = $cmd.Source } else { Fail "未找到 pnpm" }
}
$pnpmVersion = (& $PnpmCmd --version)
if ($LASTEXITCODE -ne 0) { Fail "pnpm --version 执行失败" }
Write-Ok "pnpm $pnpmVersion ($PnpmCmd)"

$WailsExe = 'C:\Users\mixiaobu\go\bin\wails.exe'
if (-not (Test-Path $WailsExe)) {
    $cmd = Get-Command wails -ErrorAction SilentlyContinue
    if ($cmd) { $WailsExe = $cmd.Source } else { Fail "未找到 wails CLI(PATH 或 %USERPROFILE%\go\bin)" }
}
$wailsVersion = (& $WailsExe version 2>$null | Select-Object -First 1)
Write-Ok "wails $wailsVersion ($WailsExe)"

# wails CLI 内部调用 `go build`,要求 go 在 PATH 上;本机 go 不在系统 PATH,
# 把已解析的 go 目录注入本脚本进程环境(子进程 wails/go 继承)。
$env:PATH = (Split-Path $GoExe -Parent) + ';' + $env:PATH

# 运行依赖探测(只报告,不阻断):WebView2 / NVML。-CI 时跳过:探测的是
# "构建机恰好装了什么",对 CI 产物无意义(GitHub windows runner 自带 WebView2/NVML 状态)。
if (-not $CI) {
    $wv2Key = 'HKLM:\SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}'
    $wv2Key64 = 'HKLM:\SOFTWARE\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}'
    $wv2 = $null
    foreach ($k in @($wv2Key, $wv2Key64)) {
        if (Test-Path $k) { $wv2 = (Get-ItemProperty $k -ErrorAction SilentlyContinue).pv; if ($wv2) { break } }
    }
    if ($wv2) { Write-Ok "WebView2 Runtime 已安装(pv=$wv2)" }
    else { Write-Host "    [!] 未检测到 WebView2 Runtime(目标机器需预装;Win11 自带)" -ForegroundColor Yellow }
    if (Test-Path 'C:\Windows\System32\nvml.dll') { Write-Ok "NVML 可用(系统 NVIDIA 驱动)" }
    else { Write-Host "    [!] 未检测到 nvml.dll(无 N 卡/驱动时 GPU 采集优雅降级)" -ForegroundColor Yellow }
} else {
    Write-Host "    [CI] 已跳过 WebView2/NVML 运行时探测"
}

# -----------------------------------------------------------------------------
# 2. 依赖校验
# -----------------------------------------------------------------------------
Write-Step "步骤 2/10:依赖校验"
& $GoExe mod verify
if ($LASTEXITCODE -ne 0) { Fail "go mod verify 失败" }
Write-Ok "go mod verify 通过"

Push-Location (Join-Path $ProjectRoot 'frontend')
try {
    & $PnpmCmd install --frozen-lockfile
    if ($LASTEXITCODE -ne 0) { Fail "pnpm install --frozen-lockfile 失败" }
    Write-Ok "pnpm 依赖与 lockfile 一致"

    # -------------------------------------------------------------------------
    # 3. 前端类型检查 + 单元测试(vitest;与 CI quality.yml 的质量门对齐)
    # -------------------------------------------------------------------------
    Write-Step "步骤 3/10:前端类型检查 + 单元测试"
    & $PnpmCmd run typecheck
    if ($LASTEXITCODE -ne 0) { Fail "pnpm run typecheck 失败" }
    Write-Ok "typecheck 通过"
    & $PnpmCmd run test
    if ($LASTEXITCODE -ne 0) { Fail "pnpm run test(vitest)失败" }
    Write-Ok "vitest 单元测试通过"

    # -------------------------------------------------------------------------
    # 4. 前端生产构建
    # -------------------------------------------------------------------------
    Write-Step "步骤 4/10:前端生产构建"
    & $PnpmCmd run build
    if ($LASTEXITCODE -ne 0) { Fail "pnpm run build 失败" }
    Write-Ok "前端构建完成(frontend/dist)"
}
finally {
    Pop-Location
}

# -----------------------------------------------------------------------------
# 5/6. Go 测试与 vet(-SkipTests 时跳过:release.yml 已在脚本外单独跑过)
# -----------------------------------------------------------------------------
if ($SkipTests) {
    Write-Host ""
    Write-Host "==> 步骤 5-6/10:Go 测试与 vet" -ForegroundColor Cyan
    Write-Host "    [SkipTests] 已跳过 go test / go vet(由调用方保证已跑)"
} else {
    Write-Step "步骤 5/10:Go 测试"
    # -timeout 30m:internal/app 的 v102 场景矩阵单包约 20min,默认 10m 会截断。
    & $GoExe test ./... -timeout 30m
    if ($LASTEXITCODE -ne 0) { Fail "go test ./... 失败" }
    Write-Ok "go test 全部通过"

    Write-Step "步骤 6/10:go vet"
    & $GoExe vet ./...
    if ($LASTEXITCODE -ne 0) { Fail "go vet 失败" }
    Write-Ok "go vet 通过"
}

# -----------------------------------------------------------------------------
# 7. 正式 wails build
# -----------------------------------------------------------------------------
Write-Step "步骤 7/10:wails build(生产模式)"
$TargetExe = Join-Path $ProjectRoot 'build\bin\TokenMonitor.exe'
# 运行中的旧实例会锁住输出 EXE(Windows 文件锁)→ 明确要求先关闭。
$running = Get-Process -Name TokenMonitor -ErrorAction SilentlyContinue |
    Where-Object { $_.Path -eq $TargetExe }
if ($running) {
    $pids = ($running | ForEach-Object { $_.Id }) -join ', '
    Fail "build\bin\TokenMonitor.exe 正被运行中的实例锁定(PID $pids),请关闭后重试"
}
& $WailsExe build
if ($LASTEXITCODE -ne 0) { Fail "wails build 失败" }
if (-not (Test-Path $TargetExe)) { Fail "wails build 完成但未找到 $TargetExe" }
Write-Ok "wails build 完成"

# -----------------------------------------------------------------------------
# 8. 验证 EXE 文件属性
# -----------------------------------------------------------------------------
Write-Step "步骤 8/10:验证 EXE 版本资源"
$vi = (Get-Item $TargetExe).VersionInfo
$vi | Format-List ProductName, FileDescription, ProductVersion, FileVersion, CompanyName, LegalCopyright, OriginalFilename, InternalName, Comments | Out-String | Write-Host
if ($vi.ProductVersion -ne $ExpectedVersion) {
    Fail "ProductVersion = '$($vi.ProductVersion)',期望 '$ExpectedVersion'"
}
if ($vi.ProductName -ne 'TokenMonitor') {
    Fail "ProductName = '$($vi.ProductName)',期望 'TokenMonitor'"
}
# 交叉校验:internal/config/config.go 的 const Version 必须与 wails.json 一致
# (两处版本源由 scripts/set-version.ps1 同步更新;不一致说明有人只手改了一处)。
$ConfigGoPath = Join-Path $ProjectRoot 'internal\config\config.go'
$configSrc = Get-Content $ConfigGoPath -Raw -Encoding UTF8
if ($configSrc -notmatch ('const Version = "' + [regex]::Escape($ExpectedVersion) + '"')) {
    Fail "internal/config/config.go 的 const Version 与 wails.json productVersion($ExpectedVersion) 不一致"
}
Write-Ok "config.go const Version 与 wails.json 一致($ExpectedVersion)"
Write-Ok "版本资源校验通过(ProductVersion=$($vi.ProductVersion))"

# -----------------------------------------------------------------------------
# 9/10. 输出 release\ + SHA256
# -----------------------------------------------------------------------------
Write-Step "步骤 9-10/10:输出 release\ 与 SHA256"
$ReleaseDir = Join-Path $ProjectRoot 'release'
if (-not (Test-Path $ReleaseDir)) { New-Item -ItemType Directory -Path $ReleaseDir | Out-Null }
$ReleaseExe = Join-Path $ReleaseDir 'TokenMonitor.exe'
# 复制策略:构建是确定性的(同输入同哈希)。若 release\ 旧文件与本次构建哈希
# 一致 → 跳过复制(从 release\ 启动的运行中实例会锁住该文件,复制并非必需);
# 否则带重试地复制,仍失败 → 明确报错(而非静默产出过期产物)。
$hash = (Get-FileHash -Algorithm SHA256 $TargetExe).Hash
$needCopy = $true
if (Test-Path $ReleaseExe) {
    if ((Get-FileHash -Algorithm SHA256 $ReleaseExe).Hash -eq $hash) {
        $needCopy = $false
        Write-Ok "release\TokenMonitor.exe 与本次构建哈希一致,跳过复制(可能被运行中实例锁定)"
    }
}
if ($needCopy) {
    $copied = $false
    foreach ($attempt in 1..3) {
        try {
            Copy-Item $TargetExe $ReleaseExe -Force -ErrorAction Stop
            $copied = $true
            break
        } catch {
            if ($attempt -lt 3) { Start-Sleep -Seconds 2 }
        }
    }
    if (-not $copied) {
        Fail "无法写入 release\TokenMonitor.exe(文件被锁定?)——请检查是否有从 release\ 目录启动的 TokenMonitor 实例在运行"
    }
}
$sizeMB = [math]::Round((Get-Item $ReleaseExe).Length / 1MB, 2)
$sumsPath = Join-Path $ReleaseDir 'SHA256SUMS.txt'
$lines = @(
    "# TokenMonitor v$ExpectedVersion 发布构建",
    "# 生成时间(UTC): $((Get-Date).ToUniversalTime().ToString('yyyy-MM-dd HH:mm:ss'))",
    "# SHA256  TokenMonitor.exe  (${sizeMB} MB)",
    "$hash  TokenMonitor.exe"
)
Set-Content -Path $sumsPath -Value $lines -Encoding UTF8

Write-Ok "release\TokenMonitor.exe(${sizeMB} MB)"
Write-Ok "release\SHA256SUMS.txt"
Write-Host ""
Write-Host "SHA256: $hash" -ForegroundColor White
Write-Host ""
Write-Host "发布构建完成 ✔  (未代码签名;WebView2/NVML 依赖说明见脚本头部注释)" -ForegroundColor Green
