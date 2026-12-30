# =============================================================================
# publish.ps1 — TokenMonitor 一键发布:版本更新 → 检查 → 提交 → 打 tag → 推送
#
# 用法:
#   .\scripts\publish.ps1 -Version 1.0.1
#
# 12 步流程(前置条件全部先校验,再动手改东西;任何一步失败 → 非零退出 + 明确错误):
#   1. 确认在 git 仓库内且 toplevel == 项目根
#   2. 确认当前分支为 main(否则报错,提示先切分支)
#   3. 确认工作区干净(git status --porcelain 非空 → 列出并报错;
#      未跟踪文件同样视为业务修改——.gitignore 已生效的前提下)
#   4. 版本格式校验(与 set-version.ps1 同一正则)
#   5. origin 必须存在;远程已有 refs/tags/v<ver> → 报错(禁止覆盖)
#   6. 调 scripts/set-version.ps1 更新版本源;CHANGELOG.md 无对应小节
#      → 自动插入 "## [x.y.z] - yyyy-MM-dd" 空骨架(提示人工填写;
#      release.yml 提取不到小节时也会 --generate-notes 兜底)
#   7. 本地必要检查:gofmt + go vet + go test ./...(计时)+ 前端 typecheck + vitest
#   8. 只提交版本相关文件(git add 显式清单)+ git commit -m "release: v<ver>"
#   9. git push origin main(禁止 force;被拒 → 报错让用户先 pull)
#  10. git tag v<ver>(本地已存在 → 报错)
#  11. git push origin refs/tags/v<ver>(禁止 force)→ 触发 release.yml
#  12. 输出 Actions 运行链接 + gh run watch 提示
#
# 失败恢复:set-version 幂等,修复问题后直接重跑本脚本即可(已完成的
# push/tag 步骤会因"远程已有标签/本地已有 tag"检查而明确报错,不会静默出错)。
# =============================================================================
param(
    [Parameter(Mandatory = $true)]
    [string]$Version
)

$ErrorActionPreference = 'Continue'
$ProjectRoot = Split-Path $PSScriptRoot -Parent
Set-Location $ProjectRoot

$script:StepNo = 0
function Step([string]$msg) {
    $script:StepNo++
    Write-Host ""
    Write-Host ("==> [{0}/12] {1}" -f $script:StepNo, $msg) -ForegroundColor Cyan
}
function Write-Ok([string]$msg) { Write-Host "    [OK] $msg" -ForegroundColor Green }
function Write-Info([string]$msg) { Write-Host "    [i] $msg" }
function Fail([string]$msg) {
    Write-Host ""
    Write-Host "[FAIL] $msg" -ForegroundColor Red
    exit 1
}

# 工具解析:优先 PATH,回退本机已知路径
function Resolve-Tool([string]$Name, [string]$Fallback) {
    $cmd = Get-Command $Name -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }
    if ($Fallback -and (Test-Path $Fallback)) { return $Fallback }
    return $null
}
$GitExe = Resolve-Tool 'git' $null
$GoExe = Resolve-Tool 'go' 'D:\go\bin\go.exe'
$PnpmCmd = Resolve-Tool 'pnpm.cmd' 'C:\Users\mixiaobu\AppData\Roaming\npm\pnpm.cmd'
if (-not $GitExe) { Fail "未找到 git(需已安装并在 PATH)" }
if (-not $GoExe) { Fail "未找到 go(D:\go\bin\go.exe 或 PATH)" }
if (-not $PnpmCmd) { Fail "未找到 pnpm(用 pnpm.cmd 规避 PS 5.1 执行策略拦截)" }

Write-Host "TokenMonitor 发布 — 项目根: $ProjectRoot" -ForegroundColor White

# ---- 1. git 仓库 + toplevel == 项目根 ----
Step "确认 git 仓库(且 toplevel == 项目根)"
$null = & $GitExe rev-parse --is-inside-work-tree 2>$null
if ($LASTEXITCODE -ne 0) { Fail "当前目录不在 git 仓库内(请先 git init 并建立基线提交)" }
$toplevel = ((& $GitExe rev-parse --show-toplevel) | Select-Object -First 1).Trim()
if ($LASTEXITCODE -ne 0 -or -not $toplevel) { Fail "无法解析 git toplevel" }
$toplevel = $toplevel -replace '/', '\'   # git 一律输出正斜杠,统一为反斜杠再比较
$rootFull = (Get-Item $ProjectRoot).FullName
if ($toplevel.TrimEnd('\').ToLower() -ne $rootFull.TrimEnd('\').ToLower()) {
    Fail "git toplevel($toplevel)!= 项目根($rootFull)——脚本必须在仓库根运行"
}
Write-Ok "git 仓库确认: $toplevel"

# ---- 2. 当前分支必须 main ----
Step "确认当前分支"
$branch = ((& $GitExe rev-parse --abbrev-ref HEAD) | Select-Object -First 1).Trim()
if ($LASTEXITCODE -ne 0 -or -not $branch) { Fail "无法解析当前分支(仓库尚无提交?请先完成基线提交;或 HEAD 已 detached)" }
if ($branch -ne 'main') { Fail "当前分支为 '$branch',发布要求 main——请先 git checkout main(或合并后切回)" }
Write-Ok "当前分支: main"

# ---- 3. 工作区必须干净(未跟踪文件也算业务修改) ----
Step "确认工作区无未提交修改"
$status = & $GitExe status --porcelain
if ($LASTEXITCODE -ne 0) { Fail "git status 执行失败" }
$dirty = @($status | Where-Object { $_.Trim() -ne '' })
if ($dirty.Count -gt 0) {
    Write-Host "    未提交/未跟踪的修改($($dirty.Count) 项):" -ForegroundColor Yellow
    $dirty | ForEach-Object { Write-Host "      $_" }
    Fail "工作区不干净:未提交的业务修改不得自动混入版本提交(请先提交或清理;确认无需入库的加进 .gitignore)"
}
Write-Ok "工作区干净"

# ---- 4. 版本格式校验(与 set-version.ps1 同一正则) ----
Step "版本格式校验"
if ($Version -notmatch '^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$') {
    Fail "版本格式非法: '$Version'(期望 x.y.z,可带 -预发布后缀,如 1.0.1 / 1.1.0-beta.1)"
}
Write-Ok "版本格式合法: $Version"

# ---- 5. origin 存在 + 远程无同名 tag ----
Step "检查远程 origin 与已有标签"
$originUrl = ((& $GitExe remote get-url origin) 2>$null | Select-Object -First 1)
if ($LASTEXITCODE -ne 0 -or -not $originUrl) { Fail "未配置远程 origin(git remote add origin <url> 后重试)" }
Write-Info "origin: $originUrl"
$remoteTag = & $GitExe ls-remote --tags origin "refs/tags/v$Version"
if ($LASTEXITCODE -ne 0) { Fail "git ls-remote 失败(网络/权限?)" }
if ($remoteTag) { Fail "远程已有标签 v$Version —— 禁止覆盖;请换版本号,或先删除远程标签(git push origin :refs/tags/v$Version)" }
Write-Ok "远程无 v$Version 标签"

# ---- 6. 更新版本源 + CHANGELOG 骨架 ----
Step "更新版本源(scripts/set-version.ps1)"
$setVer = Join-Path $ProjectRoot 'scripts\set-version.ps1'
& powershell -NoProfile -ExecutionPolicy Bypass -File $setVer -Version $Version
if ($LASTEXITCODE -ne 0) { Fail "set-version.ps1 失败(exit $LASTEXITCODE)" }

$changelog = Join-Path $ProjectRoot 'CHANGELOG.md'
$sectionHdr = "## [$Version]"
$clBytes = [System.IO.File]::ReadAllBytes($changelog)
$hasBom = ($clBytes.Length -ge 3 -and $clBytes[0] -eq 0xEF -and $clBytes[1] -eq 0xBB -and $clBytes[2] -eq 0xBF)
$clText = [System.Text.Encoding]::UTF8.GetString($clBytes, $(if ($hasBom) { 3 } else { 0 }), $clBytes.Length - $(if ($hasBom) { 3 } else { 0 }))
if ($clText -notmatch ('(?m)^## \[' + [regex]::Escape($Version) + '\]')) {
    $today = (Get-Date).ToString('yyyy-MM-dd')
    $skeleton = "$sectionHdr - $today`r`n`r`n- (待填写:本次变更条目;留空则 release.yml 用 --generate-notes 兜底)`r`n`r`n"
    $m = [regex]::Match($clText, '(?m)^## \[')
    if ($m.Success) {
        $newText = $clText.Substring(0, $m.Index) + $skeleton + $clText.Substring($m.Index)
    } else {
        $newText = $clText.TrimEnd() + "`r`n`r`n" + $skeleton
    }
    [System.IO.File]::WriteAllText($changelog, $newText, (New-Object System.Text.UTF8Encoding($hasBom)))
    Write-Ok "CHANGELOG.md 已插入空骨架小节: $sectionHdr - $today(请人工填写条目)"
} else {
    Write-Ok "CHANGELOG.md 已有 $sectionHdr 小节"
}

# 若版本文件 + CHANGELOG 均无实际变化(例如重复发布同一版本)→ 明确报错
$after = & $GitExe status --porcelain
if ($LASTEXITCODE -ne 0) { Fail "git status 执行失败" }
if (-not @($after | Where-Object { $_.Trim() -ne '' })) {
    Fail "版本源与 CHANGELOG 均无变化(当前已是 v$Version 且小节已存在)——无需发布"
}

# ---- 7. 本地必要检查 ----
Step "本地检查:gofmt / go vet / go test / 前端 typecheck / vitest"
$fmtOut = & $GoExe fmt ./...
if ($LASTEXITCODE -ne 0) { Fail "go fmt 执行失败" }
Write-Ok "go fmt 完成"
& $GoExe vet ./...
if ($LASTEXITCODE -ne 0) { Fail "go vet 失败" }
Write-Ok "go vet 通过"
$sw = [System.Diagnostics.Stopwatch]::StartNew()
# -timeout 30m:internal/app 的 v102 场景矩阵单包约 20min,默认 10m 会截断。
& $GoExe test ./... -timeout 30m
$testExit = $LASTEXITCODE
$sw.Stop()
if ($testExit -ne 0) { Fail "go test ./... 失败(耗时 $([math]::Round($sw.Elapsed.TotalSeconds,1))s)" }
Write-Ok "go test 全部通过(耗时 $([math]::Round($sw.Elapsed.TotalSeconds,1))s)"
Push-Location (Join-Path $ProjectRoot 'frontend')
try {
    & $PnpmCmd run typecheck
    if ($LASTEXITCODE -ne 0) { Fail "前端 typecheck 失败" }
    & $PnpmCmd run test
    if ($LASTEXITCODE -ne 0) { Fail "前端 vitest 单元测试失败" }
} finally { Pop-Location }
Write-Ok "前端 typecheck + vitest 通过"

# ---- 8. 只提交版本相关文件 ----
Step "提交版本相关文件"
$files = @(
    'internal/config/config.go',
    'wails.json',
    'frontend/package.json',
    'frontend/package-lock.json',
    'build/windows/info.json',
    'internal/config/config_test.go',
    'internal/app/upgrade_compat_test.go',
    'CHANGELOG.md'
)
# 只 add 实际存在的文件(如 frontend/package-lock.json 可能不存在——pnpm 项目可无 npm 锁)
$existing = @($files | Where-Object { Test-Path (Join-Path $ProjectRoot $_) })
$missing = @($files | Where-Object { -not (Test-Path (Join-Path $ProjectRoot $_)) })
if ($missing.Count -gt 0) { Write-Info "以下清单文件不存在,跳过: $($missing -join ', ')" }
& $GitExe add -- $existing
if ($LASTEXITCODE -ne 0) { Fail "git add 失败" }
$staged = & $GitExe diff --cached --name-only
if (-not $staged) { Fail "暂存区为空(版本文件应有变化)" }
Write-Info "暂存文件: $($staged -join ', ')"
& $GitExe commit -m "release: v$Version"
if ($LASTEXITCODE -ne 0) { Fail "git commit 失败" }
Write-Ok "已提交: release: v$Version"

# ---- 9. push main(禁止 force) ----
Step "推送 main(普通 push,禁止 force)"
& $GitExe push origin main
if ($LASTEXITCODE -ne 0) { Fail "push origin main 被拒——远程有新提交?请先 git pull --rebase 再重跑本脚本" }
Write-Ok "main 已推送"

# ---- 10. 本地打 tag ----
Step "打本地 tag v$Version"
$localTag = & $GitExe rev-parse -q --verify "refs/tags/v$Version"
if ($LASTEXITCODE -eq 0 -and $localTag) { Fail "本地已存在标签 v$Version(git tag -d v$Version 后重跑)" }
& $GitExe tag "v$Version"
if ($LASTEXITCODE -ne 0) { Fail "git tag 失败" }
Write-Ok "本地 tag v$Version 已创建"

# ---- 11. push tag(禁止 force)→ 触发 release.yml ----
Step "推送 tag(触发 release.yml)"
& $GitExe push origin "refs/tags/v$Version"
if ($LASTEXITCODE -ne 0) { Fail "push tag 失败(git push origin refs/tags/v$Version 可手动重试)" }
Write-Ok "tag v$Version 已推送 → Release 流水线已触发"

# ---- 12. 输出后续指引 ----
Step "完成"
$ownerRepo = $null
$m = [regex]::Match($originUrl, 'github\.com[:/](?<owner>[^/\s]+?)/(?<repo>[^/\s]+?)(\.git)?/?$')
if ($m.Success) {
    $ownerRepo = $m.Groups['owner'].Value + '/' + $m.Groups['repo'].Value
} else {
    $ownerRepo = 'mixiaobu/TokenMonitor'
    Write-Info "无法从 origin($originUrl)解析 owner/repo,回退默认值 mixiaobu/TokenMonitor"
}
Write-Ok "发布完成: v$Version"
Write-Host ""
Write-Host "    Actions 运行: https://github.com/$ownerRepo/actions/workflows/release.yml" -ForegroundColor White
Write-Host "    跟踪构建:     gh run watch --repo $ownerRepo --workflow release.yml" -ForegroundColor White
Write-Host "    或稍后查看:   gh run list --repo $ownerRepo --workflow release.yml --limit 1" -ForegroundColor White
exit 0