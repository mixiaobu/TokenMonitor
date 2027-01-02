# scripts/v106-stability.ps1 - >=4h continuous background stability run
# (Agent C, contract section 8).
#
# Flow:
#   1. build the app EXE from the current tree (record HEAD + dirty count +
#      EXE sha256 into the progress log);
#   2. isolated APPDATA data dir + config.json with a free port + TM_INSTANCE
#      suffix (single-instance gate isolation) + TOKENMONITOR_DEBUG=1;
#   3. launch app (detached, stderr -> app.err.log) + sampler (detached,
#      JSONL samples every 30s; exits when app dies or max-hours reached);
#   4. wait sampler -> stop app -> wait TM_EXIT_FILE -> run trend analysis.
#
# Usage:
#   powershell -ExecutionPolicy Bypass -File scripts\v106-stability.ps1 -Hours 4.2
#
# ASCII only (PS 5.1 console garbles CJK in scripts).

param(
    [double]$Hours = 4.2,
    [int]$Port = 9197,
    [string]$Commit = '',
    [switch]$SkipBuild
)

$ErrorActionPreference = 'Continue'
$RepoRoot = Split-Path $PSScriptRoot -Parent
$env:Path = 'C:\Go\bin;' + $env:Path

$StabDir = Join-Path $RepoRoot 'tmp\v106-stability'
$ShotsDir = Join-Path $RepoRoot 'shots\v106-stability'
New-Item -ItemType Directory -Force -Path $StabDir | Out-Null
New-Item -ItemType Directory -Force -Path $ShotsDir | Out-Null
$ProgressLog = Join-Path $ShotsDir 'progress.log'

function Write-ProgressLine([string]$Text) {
    $line = "[{0}] {1}" -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $Text
    Add-Content -Path $ProgressLog -Value $line -Encoding ASCII
    Write-Host $line
}

Write-ProgressLine "stability run start (hours=$Hours port=$Port)"

# ---- tree state + build ----
$Head = (git -C $RepoRoot rev-parse HEAD).Trim()
$Dirty = (git -C $RepoRoot status --porcelain | Measure-Object).Count
Write-ProgressLine "tree: HEAD=$Head dirty=$Dirty"

$AppExe = Join-Path $RepoRoot 'tmp\v106-stability-app.exe'
if (-not $SkipBuild) {
    # Prefer wails build (production shape: GUI subsystem + WebView2 process
    # tree + bindings). Plain `go build` produces a console-subsystem EXE that
    # does NOT spawn msedgewebview2 children -> WebView2 stability metrics
    # would read zero. Fallback: plain go build (metrics caveat logged).
    $WailsExe = Join-Path $env:USERPROFILE 'go\bin\wails.exe'
    $wailsOK = $false
    if (Test-Path $WailsExe) {
        Push-Location $RepoRoot
        try {
            & $WailsExe build *> (Join-Path $StabDir 'wails-build.log')
            if ($LASTEXITCODE -eq 0 -and (Test-Path (Join-Path $RepoRoot 'build\bin\TokenMonitor.exe'))) {
                Copy-Item (Join-Path $RepoRoot 'build\bin\TokenMonitor.exe') $AppExe -Force
                $wailsOK = $true
            }
        } finally {
            Pop-Location
        }
    }
    if (-not $wailsOK) {
        Write-ProgressLine "wails build unavailable/failed; falling back to plain go build (WebView2 child metrics may undercount)"
        Push-Location $RepoRoot
        try {
            & go build -o $AppExe .
            if ($LASTEXITCODE -ne 0) { throw "app build failed" }
        } finally {
            Pop-Location
        }
    }
}
if (-not (Test-Path $AppExe)) { throw "app exe missing: $AppExe" }
$ExeSha = (Get-FileHash $AppExe -Algorithm SHA256).Hash
Write-ProgressLine "app exe sha256=$ExeSha"

# ---- port free check ----
$portBusy = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue
if ($portBusy) { throw "port $Port already in use (pid $($portBusy.OwningProcess))" }

# ---- fresh isolated data dir ----
# Unique per run: consecutive runs reusing one appdata path showed a
# WebView2 anomaly (browser process not spawned; smoke3/smoke4 2027-01-02,
# cause not fully isolated - no stale handles found afterwards). Fresh paths
# verified good (probe10/11/13/14). Old run dirs pruned (keep 2).
$AppDataRoot = Join-Path $StabDir ('appdata-' + (Get-Date -Format 'yyyyMMdd-HHmmss'))
$DataDir = Join-Path $AppDataRoot 'TokenMonitor'
Get-ChildItem $StabDir -Directory -Filter 'appdata-*' -ErrorAction SilentlyContinue |
    Sort-Object Name -Descending | Select-Object -Skip 2 |
    ForEach-Object { Remove-Item $_.FullName -Recurse -Force -ErrorAction SilentlyContinue }
New-Item -ItemType Directory -Force -Path $DataDir | Out-Null
# Minimal config: applyDefaults() fills engine/collection defaults; only the
# port must differ from the user's 9191.
$cfg = '{' + '"network":{' + '"port":' + $Port + '}}'
[System.IO.File]::WriteAllText((Join-Path $DataDir 'config.json'), $cfg)

$AppLog = Join-Path $StabDir 'app.log'
$AppErrLog = Join-Path $StabDir 'app.err.log'
$ExitFile = Join-Path $StabDir 'exit.txt'
Remove-Item $ExitFile -Force -ErrorAction SilentlyContinue

# ---- launch app ----
$InstanceId = 'v106stab-' + (Get-Date -Format 'HHmmss')
$envBackup = @{}
$envBackup['APPDATA'] = $env:APPDATA
$env:APPDATA = $AppDataRoot
$env:TM_INSTANCE = $InstanceId
$env:TOKENMONITOR_DEBUG = '1'
$env:TM_EXIT_FILE = $ExitFile

$app = Start-Process -FilePath $AppExe -WorkingDirectory $RepoRoot -WindowStyle Hidden -PassThru `
    -RedirectStandardOutput $AppLog -RedirectStandardError $AppErrLog
Write-ProgressLine "app launched pid=$($app.Id) instance=$InstanceId"

# ---- wait health ----
$healthOK = $false
$deadline = (Get-Date).AddSeconds(90)
while ((Get-Date) -lt $deadline) {
    Start-Sleep -Milliseconds 2000
    try {
        $r = Invoke-WebRequest -Uri "http://127.0.0.1:$Port/api/v1/health" -UseBasicParsing -TimeoutSec 5
        if ($r.StatusCode -eq 200) { $healthOK = $true; break }
    } catch { }
}
if (-not $healthOK) {
    Write-ProgressLine "app failed to become healthy within 90s; aborting"
    Stop-Process -Id $app.Id -Force -ErrorAction SilentlyContinue
    $env:APPDATA = $envBackup['APPDATA']
    exit 1
}
Write-ProgressLine "app healthy"

# ---- launch sampler ----
$SamplerExe = Join-Path $RepoRoot 'tmp\v106-stability.exe'
if (-not (Test-Path $SamplerExe)) { throw "sampler exe missing: $SamplerExe" }
$SamplesPath = Join-Path $ShotsDir 'samples.jsonl'
Remove-Item $SamplesPath -Force -ErrorAction SilentlyContinue
$MaxHours = $Hours + 0.05
$sampler = Start-Process -FilePath $SamplerExe -WorkingDirectory $RepoRoot -WindowStyle Hidden -PassThru `
    -ArgumentList '-mode', 'sample', '-pid', "$($app.Id)", '-base', "http://127.0.0.1:$Port", `
        '-datadir', $DataDir, '-out', $SamplesPath, '-interval', '30', `
        '-max-hours', "$MaxHours", '-log', $AppErrLog `
    -RedirectStandardOutput (Join-Path $StabDir 'sampler.out.log') `
    -RedirectStandardError (Join-Path $StabDir 'sampler.err.log')
Write-ProgressLine "sampler launched pid=$($sampler.Id) (max-hours=$MaxHours)"

# ---- wait sampler (exits at max-hours or when app dies) ----
$sampler.WaitForExit()
Write-ProgressLine "sampler exited"

# ---- stop app if still alive ----
$appAlive = Get-Process -Id $app.Id -ErrorAction SilentlyContinue
if ($appAlive) {
    Write-ProgressLine "stopping app pid=$($app.Id)"
    Stop-Process -Id $app.Id -Force
    $waitDeadline = (Get-Date).AddSeconds(30)
    while ((Get-Date) -lt $waitDeadline -and -not (Test-Path $ExitFile)) {
        Start-Sleep -Milliseconds 1000
    }
}
if (Test-Path $ExitFile) {
    Write-ProgressLine "exit file: $(Get-Content $ExitFile -Raw)"
} else {
    Write-ProgressLine "no exit file (force-killed or TM_EXIT_FILE not honored)"
}

# ---- restore env ----
$env:APPDATA = $envBackup['APPDATA']
Remove-Item Env:TM_INSTANCE -ErrorAction SilentlyContinue
Remove-Item Env:TOKENMONITOR_DEBUG -ErrorAction SilentlyContinue
Remove-Item Env:TM_EXIT_FILE -ErrorAction SilentlyContinue

# ---- analyze ----
$TrendMd = Join-Path $ShotsDir 'trend.md'
# Start-Process (not `& exe`): in a detached hidden host PS 5.1 raises
# SetConsoleWindowTitle broken-pipe exceptions around native calls, which can
# abort the pipeline before the child even runs.
$analyze = Start-Process -FilePath $SamplerExe -WorkingDirectory $RepoRoot -WindowStyle Hidden -PassThru `
    -ArgumentList '-mode', 'analyze', '-in', $SamplesPath, '-out', $TrendMd, '-segment-min', '30' `
    -RedirectStandardOutput (Join-Path $ShotsDir 'analyze.out.log') `
    -RedirectStandardError (Join-Path $ShotsDir 'analyze.err.log')
$analyze.WaitForExit()
if ($analyze.ExitCode -ne 0) { Write-ProgressLine "analyze exited $($analyze.ExitCode)" }
Write-ProgressLine "stability run complete: samples=$SamplesPath trend=$TrendMd"
