# v102-measure.ps1 — 测试耗时测量工具（Agent D，契约 §7）。
#
# 对指定工作树运行 go test 测量阶段，结果写 tests/.perf-timing/<tag>-*.{json,txt}。
# 建议用分离进程运行（DSH 后台 job 有 ~12.5min 上限，全量测量 >20min）：
#   Start-Process powershell.exe -ArgumentList '-NoProfile','-ExecutionPolicy','Bypass',
#     '-File','scripts\v102-measure.ps1','-Workdir','<repo>','-Tag','after','-Phases','race,build'
#
# -Phases 取值（逗号分隔）：
#   normal  go test ./... -json（默认门禁：矩阵/基线测量 SKIP）
#   race    go test -race ./...
#   build   go build .（正式构建计时，热缓存）
#   fullapp TM_V102_FULL=1 go test ./internal/app（全路径验证：矩阵+基线+Quick）
param(
    [Parameter(Mandatory = $true)][string]$Workdir,
    [Parameter(Mandatory = $true)][string]$Tag,
    [string]$Phases = 'normal,race,build,fullapp'
)
$ErrorActionPreference = 'Continue'
$env:Path = "C:\Go\bin;" + $env:Path
$env:CC = "gcc"
$env:CGO_ENABLED = "1"
$out = Join-Path $Workdir 'tests\.perf-timing'
if (-not (Test-Path $out)) { New-Item -ItemType Directory -Force -Path $out | Out-Null }
Set-Location $Workdir
$phaseList = $Phases.Split(',') | ForEach-Object { $_.Trim().ToLower() }
$progress = Join-Path $out "$Tag-PROGRESS.txt"
"START $(Get-Date -Format o) workdir=$Workdir phases=$Phases head=$((git rev-parse HEAD) 2>$null)" |
    Out-File $progress -Encoding utf8

foreach ($phase in $phaseList) {
    $sw = [Diagnostics.Stopwatch]::StartNew()
    switch ($phase) {
        'normal' {
            & go test ./... -json -count=1 -timeout 60m > (Join-Path $out "$Tag-all.json") 2> (Join-Path $out "$Tag-all.stderr.txt")
        }
        'race' {
            & go test -race ./... -count=1 -timeout 90m > (Join-Path $out "$Tag-race.txt") 2>&1
        }
        'build' {
            & go build -o (Join-Path $out "$Tag-build.exe") .
        }
        'fullapp' {
            $env:TM_V102_FULL = '1'
            & go test ./internal/app -json -count=1 -timeout 60m > (Join-Path $out "$Tag-fullapp.json") 2> (Join-Path $out "$Tag-fullapp.stderr.txt")
            Remove-Item Env:TM_V102_FULL
        }
        default {
            "SKIP unknown phase: $phase" | Out-File $progress -Append -Encoding utf8
            continue
        }
    }
    $exit = $LASTEXITCODE
    $sw.Stop()
    $key = $phase.ToUpper()
    "$($key)_S=$($sw.Elapsed.TotalSeconds) EXIT=$exit" | Out-File (Join-Path $out "$Tag-$phase.duration.txt") -Encoding utf8
    "$phase done $(Get-Date -Format o) elapsed=$($sw.Elapsed.TotalSeconds)s exit=$exit" |
        Out-File $progress -Append -Encoding utf8
}
"ALL_DONE $(Get-Date -Format o)" | Out-File (Join-Path $out "$Tag-DONE.txt") -Encoding utf8