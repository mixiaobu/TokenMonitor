# =============================================================================
# set-version.ps1 — TokenMonitor 版本号统一更新(唯一版本写入口)
#
# 用法:
#   .\scripts\set-version.ps1 -Version 1.0.1
#
# 行为:
#   - 版本格式:严格 semver 核心 ^\d+\.\d+\.\d+$,另允许预发布后缀
#     (-alpha/-beta/-rc 等,对应 release.yml 的 v1.1.0-beta.1 类 tag)。
#   - 幂等:当前版本 == 目标版本 → 提示"已是该版本",直接成功退出(exit 0)。
#   - 更新以下版本源(精确上下文替换 + 出现次数校验,不做全文盲替换):
#       internal/config/config.go        const Version = "x.y.z"
#       wails.json                       info.productVersion
#       frontend/package.json            顶层 version
#       frontend/package-lock.json       根包两处 version(packages[""] 同步)
#       build/windows/info.json          仅当含版本字面量时替换(当前为
#                                        {{.Info.ProductVersion}} 模板,自动跳过)
#       internal/config/config_test.go   断言字面量
#       internal/app/upgrade_compat_test.go 断言 + 错误消息字面量
#   - 不改 CHANGELOG.md / README.md(由 publish.ps1 插骨架、人工填条目)。
#   - 保留各文件原有 BOM 状态(PS 5.1 下含中文文件必须 UTF-8 BOM)。
#   - 改后最小验证:go build ./internal/config/ + 逐文件读回确认。
# =============================================================================
param(
    [Parameter(Mandatory = $true)]
    [string]$Version
)

$ErrorActionPreference = 'Continue'
$ProjectRoot = Split-Path $PSScriptRoot -Parent
Set-Location $ProjectRoot

function Write-Ok([string]$msg) { Write-Host "    [OK] $msg" -ForegroundColor Green }
function Write-Info([string]$msg) { Write-Host "    [i] $msg" }
function Fail([string]$msg) {
    Write-Host ""
    Write-Host "[FAIL] $msg" -ForegroundColor Red
    exit 1
}

# ---- UTF-8/BOM 安全的读写(PS 5.1:Get-Content 默认 ANSI 会读坏中文) ----
function Read-Text([string]$Path) {
    $bytes = [System.IO.File]::ReadAllBytes($Path)
    if ($bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF) {
        return @{ Text = [System.Text.Encoding]::UTF8.GetString($bytes, 3, $bytes.Length - 3); Bom = $true }
    }
    return @{ Text = [System.Text.Encoding]::UTF8.GetString($bytes); Bom = $false }
}
function Write-Text([string]$Path, [string]$Text, [bool]$Bom) {
    $enc = New-Object System.Text.UTF8Encoding($Bom)
    [System.IO.File]::WriteAllText($Path, $Text, $enc)
}
# 精确替换:出现次数必须等于 $Expected,否则报错退出(防止误替换/漏替换)
function Replace-Exact([string]$RelPath, [string]$Old, [string]$New, [int]$Expected) {
    $path = Join-Path $ProjectRoot $RelPath
    if (-not (Test-Path $path)) { Fail "文件不存在: $RelPath" }
    $r = Read-Text $path
    $cnt = ([regex]::Matches($r.Text, [regex]::Escape($Old))).Count
    if ($cnt -ne $Expected) {
        Fail ($RelPath + ' 中 "' + $Old + '" 出现 ' + $cnt + ' 次,期望 ' + $Expected + ' 次(文件内容与预期不符,已中止,未写入)')
    }
    Write-Text $path ($r.Text.Replace($Old, $New)) $r.Bom
    Write-Ok "$RelPath : 替换 $cnt 处"
}
# 正则替换(JSON 键值对,容错冒号两侧空白差异):匹配次数必须等于 $Expected
function Replace-Json([string]$RelPath, [string]$Pattern, [string]$Replacement, [int]$Expected) {
    $path = Join-Path $ProjectRoot $RelPath
    if (-not (Test-Path $path)) { Fail "文件不存在: $RelPath" }
    $r = Read-Text $path
    $cnt = ([regex]::Matches($r.Text, $Pattern)).Count
    if ($cnt -ne $Expected) {
        Fail ($RelPath + ' 中模式 [' + $Pattern + '] 匹配 ' + $cnt + ' 次,期望 ' + $Expected + ' 次(文件内容与预期不符,已中止,未写入)')
    }
    Write-Text $path ([regex]::Replace($r.Text, $Pattern, $Replacement)) $r.Bom
    Write-Ok ($RelPath + ' : 替换 ' + $cnt + ' 处')
}

Write-Host "TokenMonitor 版本更新 — 项目根: $ProjectRoot" -ForegroundColor White

# (a) 版本格式校验
if ($Version -notmatch '^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$') {
    Fail "版本格式非法: '$Version'(期望 x.y.z,可带 -预发布后缀,如 1.0.1 / 1.1.0-beta.1)"
}

# 读当前版本(单一事实来源:internal/config/config.go)
$configRel = 'internal\config\config.go'
$configPath = Join-Path $ProjectRoot $configRel
if (-not (Test-Path $configPath)) { Fail "未找到 $configRel" }
$cfg = Read-Text $configPath
$m = [regex]::Match($cfg.Text, 'const Version = "([^"]+)"')
if (-not $m.Success) { Fail ($configRel + ' 中未找到 const Version = "..."') }
$old = $m.Groups[1].Value
Write-Info "当前版本: $old  →  目标版本: $Version"

# (b) 幂等:已是目标版本 → 直接成功
if ($old -eq $Version) {
    Write-Host ""
    Write-Ok "已是该版本($Version),无需变更(幂等退出)"
    exit 0
}

$newQ = '"' + $Version + '"'
$oldQ = '"' + $old + '"'

# (c) 更新各版本源(精确上下文 + 次数校验)
Write-Host ""
Write-Host "==> 更新版本源文件" -ForegroundColor Cyan
Replace-Exact $configRel ('const Version = ' + $oldQ) ('const Version = ' + $newQ) 1
# wails.json / package.json:用正则容错冒号两侧空白(紧凑 JSON 也能替换);
# package.json 的依赖键是包名而非 "version",不会误伤。
# 注意:捕获组 ${1}/${2} 已含引号,替换串只放裸版本号。
Replace-Json 'wails.json' ('("productVersion"\s*:\s*")' + [regex]::Escape($old) + '(")') ('${1}' + $Version + '${2}') 1
Replace-Json 'frontend\package.json' ('("version"\s*:\s*")' + [regex]::Escape($old) + '(")') ('${1}' + $Version + '${2}') 1

# package-lock.json:根包两处顶层 version(顶层与 packages[""] 内),
# 依赖包的同名版本(如某依赖恰好也是 x.y.z)不受影响 —— 以 name 行作上下文锚点。
$lockRel = 'frontend\package-lock.json'
$lockPath = Join-Path $ProjectRoot $lockRel
if (Test-Path $lockPath) {
    $r = Read-Text $lockPath
    $pat = '("tokenmonitor-frontend",\r?\n(?:  |      )"version": )"' + [regex]::Escape($old) + '"'
    $mc = ([regex]::Matches($r.Text, $pat)).Count
    if ($mc -ne 2) { Fail "$lockRel 锚定版本行出现 $mc 次,期望 2 次(文件结构与预期不符,未写入)" }
    $rep = [regex]::Replace($r.Text, $pat, ('${1}' + $newQ))
    Write-Text $lockPath $rep $r.Bom
    Write-Ok ($lockRel + ' : 替换 ' + $mc + ' 处(根包顶层 + packages[""])')
} else {
    Write-Info "$lockRel 不存在,跳过"
}

# build/windows/info.json:当前为 {{.Info.ProductVersion}} 模板(无版本字面量),
# 有字面量才替换,否则明确报告跳过 —— 不盲改模板。
$infoRel = 'build\windows\info.json'
$infoPath = Join-Path $ProjectRoot $infoRel
if (Test-Path $infoPath) {
    $r = Read-Text $infoPath
    if ($r.Text.Contains($oldQ)) {
        $cnt = ([regex]::Matches($r.Text, [regex]::Escape($oldQ))).Count
        Write-Text $infoPath ($r.Text.Replace($oldQ, $newQ)) $r.Bom
        Write-Ok "$infoRel : 替换 $cnt 处版本字面量"
    } else {
        Write-Info "$infoRel 为模板文件({{.Info.ProductVersion}}),无版本字面量,跳过(wails build 自动注入)"
    }
} else {
    Write-Info "$infoRel 不存在,跳过"
}

# 测试断言(精确上下文替换,不全文盲替换旧版本号)
$cfgTestRel = 'internal\config\config_test.go'
Replace-Exact $cfgTestRel ('s.About.Version != ' + $oldQ) ('s.About.Version != ' + $newQ) 1
$upRel = 'internal\app\upgrade_compat_test.go'
Replace-Exact $upRel ('settings.About.Version != ' + $oldQ) ('settings.About.Version != ' + $newQ) 2
Replace-Exact $upRel ('want ' + $old + '(必须随二进制') ('want ' + $Version + '(必须随二进制') 1
# 注意:此处旧版本两侧只有**一个**引号(Errorf 字符串的右引号),形如:want 1.0.0", settings.About.Version)
Replace-Exact $upRel ('want ' + $old + '", settings.About.Version)') ('want ' + $Version + '", settings.About.Version)') 1

# (d) 最小验证
Write-Host ""
Write-Host "==> 最小验证" -ForegroundColor Cyan
$GoExe = $null
$cmd = Get-Command go -ErrorAction SilentlyContinue
if ($cmd) { $GoExe = $cmd.Source }
elseif (Test-Path 'D:\go\bin\go.exe') { $GoExe = 'D:\go\bin\go.exe' }
if ($GoExe) {
    & $GoExe build ./internal/config/
    if ($LASTEXITCODE -ne 0) { Fail "go build ./internal/config/ 失败" }
    Write-Ok "go build ./internal/config/ 通过"
} else {
    Write-Host "    [!] 未找到 go,跳过编译验证(读回校验仍执行)" -ForegroundColor Yellow
}

$chk = Read-Text $configPath
if ($chk.Text -notmatch ('const Version = "' + [regex]::Escape($Version) + '"')) { Fail "读回校验失败: $configRel" }
$wjp = Join-Path $ProjectRoot 'wails.json'
$wj = (Get-Content $wjp -Raw -Encoding UTF8) | ConvertFrom-Json
if ($wj.info.productVersion -ne $Version) { Fail "读回校验失败: wails.json productVersion=$($wj.info.productVersion)" }
$pjp = Join-Path $ProjectRoot 'frontend\package.json'
$pj = (Get-Content $pjp -Raw -Encoding UTF8) | ConvertFrom-Json
if ($pj.version -ne $Version) { Fail "读回校验失败: frontend/package.json version=$($pj.version)" }
$ct = (Read-Text (Join-Path $ProjectRoot $cfgTestRel)).Text
if ($ct -notmatch ([regex]::Escape('s.About.Version != ' + $newQ))) { Fail "读回校验失败: $cfgTestRel" }
$ut = (Read-Text (Join-Path $ProjectRoot $upRel)).Text
if ($ut.Contains('!= ' + $oldQ) -or $ut.Contains('want ' + $old + '(')) { Fail "读回校验失败: $upRel 仍有旧版本残留" }
Write-Ok "读回校验通过(config.go / wails.json / package.json / 测试断言)"

Write-Host ""
Write-Ok "版本已更新: $old → $Version"
Write-Host "    [提醒] CHANGELOG.md 与 README.md 未改动:发布前请在 CHANGELOG 补 '## [$Version] - yyyy-MM-dd' 小节(publish.ps1 会自动插空骨架)。" -ForegroundColor Yellow
exit 0
