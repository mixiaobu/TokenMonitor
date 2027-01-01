# v105r3-regression.ps1 - R3 key-page regression driver (Agent E, contract §5/§7).
# Runs, in order, against isolated instances (user's 9191 never touched):
#   1. scripts/phase6-e2e.mjs        (instance 9201, ALL scenarios incl. browser)
#   2. tests/e2e-phase6-api.js       (MONITOR_BASE=9201; dynamic-port B7a/B7b)
#   3. scripts/v103-live-acceptance.mjs (self-contained dom-server + wails EXE)
#   4. scripts/v105r2-matrix.mjs     (instance 9202, idle state, 9 vp x 4 pages x 2 themes)
# Re-runnable for stability data: -RunTag changes the log/JSON names only.
# Logs + summary JSON land in shots/v105r3-regression/. ASCII only.
param(
    [int]$PortE2e = 9201,
    [int]$PortMatrix = 9202,
    [string]$InstanceE2e = "v105r3e2e",
    [string]$InstanceMatrix = "v105r3mat",
    [string]$Exe = "",
    [string]$EngineUrl = "http://127.0.0.1:9091",
    [string]$RunTag = "",
    [switch]$SkipPhase6,
    [switch]$SkipApi,
    [switch]$SkipV103,
    [switch]$SkipMatrix
)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }
if ($Exe -eq "") { $Exe = Join-Path $repo "tmp\v105r3-e\TokenMonitor.exe" }
if ($RunTag -eq "") { $RunTag = Get-Date -Format "yyyyMMdd-HHmmss" }
$OutDir = Join-Path $repo "shots\v105r3-regression"
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Force -Path $OutDir | Out-Null }
function Log([string]$m) { Write-Host ("[{0:HH:mm:ss}] {1}" -f (Get-Date), $m) }
$env:Path = "C:\Go\bin;C:\Users\mixiaobu\go\bin;" + $env:Path

function Ensure-Instance([int]$port, [string]$instance) {
    try {
        $h = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $port) -TimeoutSec 3
        if ($h.status) { Log ("instance {0} already healthy on {1}" -f $instance, $port); return $true }
    } catch { }
    Log ("starting instance {0} on port {1}" -f $instance, $port)
    $args2 = @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", "scripts\v105-instance.ps1", "-Action", "Start", "-Port", "$port", "-Instance", $instance, "-Exe", $Exe, "-EngineUrl", $EngineUrl, "-Force")
    $p = Start-Process powershell.exe -ArgumentList $args2 -PassThru -WindowStyle Hidden
    if (-not $p.WaitForExit(150000)) { Log "ERROR: instance start timeout"; try { $p.Kill() } catch { }; return $false }
    $p.Refresh()
    return ($p.ExitCode -eq 0)
}

function Run-Suite([string]$name, [string]$exeCmd, [string[]]$cmdArgs, [int]$timeoutMs, [hashtable]$envExtra) {
    Log ("=== {0} ===" -f $name)
    $logF = Join-Path $OutDir ("{0}-{1}.log" -f $RunTag, $name)
    $errF = $logF + ".err"
    foreach ($k in $envExtra.Keys) { Set-Item -Path ("Env:" + $k) -Value $envExtra[$k] }
    $p = Start-Process $exeCmd -ArgumentList $cmdArgs -PassThru -WindowStyle Hidden -RedirectStandardOutput $logF -RedirectStandardError $errF
    if (-not $p.WaitForExit($timeoutMs)) { Log ("{0} TIMEOUT" -f $name); try { $p.Kill() } catch { } }
    $p.Refresh()
    Log ("{0} exit={1} log={2}" -f $name, $p.ExitCode, (Split-Path -Leaf $logF))
    return [int]$p.ExitCode
}

$summary = [ordered]@{ run_tag = $RunTag; started_at = (Get-Date).ToString("s"); suites = @() }

# ---- 1. phase6-e2e (all scenarios, browser enabled) ----
if (-not $SkipPhase6) {
    if (-not (Ensure-Instance $PortE2e $InstanceE2e)) { Log "FATAL: e2e instance not healthy"; }
    else {
        # NOTE: no empty-string args here - Start-Process -ArgumentList rejects
        # null/empty array elements (run1 lost the whole phase6-e2e suite to it).
        $code = Run-Suite "phase6-e2e" "node" @(
            "scripts\phase6-e2e.mjs",
            "--base-url", "http://127.0.0.1:$PortE2e",
            "--alt-port", "9293",
            "--cycles", "10"
        ) 1500000 @{}
        $summary.suites += [ordered]@{ name = "phase6-e2e"; exit = $code }
    }
}

# ---- 2. e2e-phase6-api ----
if (-not $SkipApi) {
    if (-not (Ensure-Instance $PortE2e $InstanceE2e)) { Log "FATAL: api instance not healthy"; }
    else {
        $outJson = Join-Path $OutDir ("{0}-e2e-api.json" -f $RunTag)
        $code = Run-Suite "e2e-api" "node" @(
            "tests\e2e-phase6-api.js",
            "--out", $outJson
        ) 900000 @{ MONITOR_BASE = "http://127.0.0.1:$PortE2e" }
        $summary.suites += [ordered]@{ name = "e2e-api"; exit = $code; json = $outJson }
    }
}

# ---- 3. v103 live acceptance (6 cases; self-contained infra) ----
if (-not $SkipV103) {
    $code = Run-Suite "v103-live-acceptance" "node" @(
        "scripts\v103-live-acceptance.mjs",
        "--engine-url", $EngineUrl
    ) 1800000 @{}
    $summary.suites += [ordered]@{ name = "v103-live-acceptance"; exit = $code }
}

# ---- 4. matrix quick run (idle state) ----
if (-not $SkipMatrix) {
    if (-not (Ensure-Instance $PortMatrix $InstanceMatrix)) { Log "FATAL: matrix instance not healthy"; }
    else {
        $matOut = Join-Path $repo "shots\v105r3-matrix"
        $code = Run-Suite "matrix-idle" "node" @(
            "scripts\v105r2-matrix.mjs",
            "--base-url", "http://127.0.0.1:$PortMatrix",
            "--engine-url", $EngineUrl,
            "--states", "idle",
            "--out", $matOut,
            "--tag", "v105r3"
        ) 2400000 @{}
        $summary.suites += [ordered]@{ name = "matrix-idle"; exit = $code; out = $matOut }
    }
}

$summary.finished_at = (Get-Date).ToString("s")
($summary | ConvertTo-Json -Depth 6) | Out-File (Join-Path $OutDir ("{0}-summary.json" -f $RunTag)) -Encoding utf8
Log "=== regression driver done ==="
foreach ($s in $summary.suites) { Log ("  {0}: exit={1}" -f $s.name, $s.exit) }
$bad = @($summary.suites | Where-Object { $_.exit -ne 0 })
if ($bad.Count -gt 0) { exit 1 }
exit 0