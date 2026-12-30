# stability-monitor.ps1 — Agent F, Phase 5 task 1: long-running stability baseline.
# Records one JSON line per tick (default 60 s) into -OutFile. Detached-safe:
#   Start-Process pwsh -ArgumentList '-File','<this>','-OutFile','...','-DurationMin',75 ...
# Metrics per tick (16):
#   1 ts  2 uptime_s (process)  3 go_cpu_pct_1core  4 webview2_cpu_pct_1core
#   5 ws_mb  6 private_mb  7 go_heap_alloc_mb  8 goroutines  9 handles
#  10 sse_conns (established TCP conns to API port)  11 db_mb  12 wal_mb
#  13 collect_samples (+recorded_requests)  14 collect_errors (non-null last_error count)
#  15 engine_online (+engine_uptime_s)  16 nvml_available + http_ms (API latency)
# go_heap/goroutines: read from $ApiBase/api/v1/debug/stats IF the app exposes it
#   (gated debug endpoint, TOKENMONITOR_DEBUG=1); otherwise null (pre-fix baseline).
# Phase: read -PhaseFile every tick; transitions appended to <OutFile>.phases.log.
# Reuse for the final candidate: same script, new -OutFile (and -ExePid if restarted).
param(
    [string]$OutFile     = "docs\evidence\stability-run1.log",
    [string]$PhaseFile   = "docs\evidence\stability-phase.txt",
    [int]$IntervalSec    = 60,
    [int]$DurationMin    = 75,
    [string]$ApiBase     = "http://127.0.0.1:9191",
    [string]$AppName     = "TokenMonitor",
    [string]$WebviewName = "msedgewebview2",
    [string]$DataDir     = (Join-Path $env:APPDATA "TokenMonitor")
)
$ErrorActionPreference = "Continue"
$ProgressPreference    = "SilentlyContinue"

# Resolve paths relative to repo root (script lives in <root>\scripts).
$root = Split-Path -Parent $PSScriptRoot
if (-not [System.IO.Path]::IsPathRooted($OutFile))   { $OutFile   = Join-Path $root $OutFile }
if (-not [System.IO.Path]::IsPathRooted($PhaseFile)) { $PhaseFile = Join-Path $root $PhaseFile }
$phaseLog = $OutFile + ".phases.log"
$evDir = Split-Path -Parent $OutFile
New-Item -ItemType Directory -Force -Path $evDir | Out-Null

$uri = [Uri]$ApiBase
$apiPort = if ($uri.Port -gt 0) { $uri.Port } else { 80 }
$dbPath  = Join-Path $DataDir "monitor.db"
$walPath = Join-Path $DataDir "monitor.db-wal"

$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
function Stamp { (Get-Date).ToString("yyyy-MM-dd HH:mm:ss") }
function Emit($o) {
    $line = $o | ConvertTo-Json -Compress -Depth 6
    [System.IO.File]::AppendAllText($OutFile, $line + "`r`n", $utf8NoBom)
}
function EmitRaw([string]$text) {
    [System.IO.File]::AppendAllText($phaseLog, $text + "`r`n", $utf8NoBom)
}
function Get-ProcAgg {
    param([string]$Name)
    $ps = @(Get-Process -Name $Name -ErrorAction SilentlyContinue)
    if ($ps.Count -eq 0) { return $null }
    [ordered]@{
        count    = $ps.Count
        cpu_s    = [math]::Round((($ps | ForEach-Object { $_.TotalProcessorTime.TotalSeconds } | Measure-Object -Sum).Sum), 3)
        ws_mb    = [math]::Round((($ps | Measure-Object WorkingSet64 -Sum).Sum) / 1MB, 1)
        pm_mb    = [math]::Round((($ps | Measure-Object PrivateMemorySize64 -Sum).Sum) / 1MB, 1)
        handles  = [int](($ps | Measure-Object Handles -Sum).Sum)
        threads  = [int](($ps | ForEach-Object { $_.Threads.Count } | Measure-Object -Sum).Sum)
        start    = ($ps | Sort-Object StartTime | Select-Object -First 1).StartTime
    }
}
function Try-Json {
    param([string]$Url, [int]$TimeoutSec = 8)
    try {
        $r = Invoke-RestMethod -Uri $Url -TimeoutSec $TimeoutSec
        return @{ ok = $true; data = $r }
    } catch {
        return @{ ok = $false; err = "$_" }
    }
}

# ---- startup header -------------------------------------------------------
$appProcs = @(Get-Process -Name $AppName -ErrorAction SilentlyContinue)
if ($appProcs.Count -eq 0) { Emit @{ ev = "abort"; reason = "process $AppName not running"; ts = Stamp }; exit 2 }
$mainPid = ($appProcs | Sort-Object StartTime | Select-Object -First 1).Id
$procStart = ($appProcs | Sort-Object StartTime | Select-Object -First 1).StartTime
$exePath = ""
try { $exePath = (Get-Process -Id $mainPid).Path } catch { $exePath = "unknown" }
$debugAvail = $false
$dbg = Try-Json "$ApiBase/api/v1/debug/stats" 3
if ($dbg.ok) { $debugAvail = $true }
Emit @{
    ev = "start"; ts = Stamp; pid = $mainPid; exe = $exePath; proc_start = $procStart.ToString("o")
    api = $ApiBase; interval_sec = $IntervalSec; duration_min = $DurationMin
    db = $dbPath; debug_endpoint = $debugAvail
    note = "go_heap/goroutines via debug endpoint only when debug_endpoint=true; sse_conns = established TCP conns on port $apiPort (includes desktop window + any browser/curl clients)"
}
EmitRaw "phase file: $PhaseFile"

$lastPhase = ""
$prevGo = Get-ProcAgg -Name $AppName
$prevWv = Get-ProcAgg -Name $WebviewName
$prevAt = Get-Date
$deadline = (Get-Date).AddMinutes($DurationMin)
$sampleCount = 0; $errCount = 0

while ((Get-Date) -lt $deadline) {
    $tickStart = Get-Date
    $rec = [ordered]@{ ts = Stamp; epoch = [DateTimeOffset]::Now.ToUnixTimeSeconds() }
    $tickErrs = @()

    # -- phase marker -------------------------------------------------------
    try {
        if (Test-Path $PhaseFile) {
            $ph = (Get-Content $PhaseFile -Raw -ErrorAction SilentlyContinue)
            if ($ph) { $ph = $ph.Trim() } else { $ph = "" }
        } else { $ph = "" }
    } catch { $ph = ""; $tickErrs += "phase_read:$_" }
    $rec.phase = $ph
    if ($ph -ne $lastPhase) {
        EmitRaw "[$(Stamp)] phase -> $ph"
        $lastPhase = $ph
    }

    # -- process metrics (CPU over the inter-tick window) --------------------
    $go = Get-ProcAgg -Name $AppName
    $wv = Get-ProcAgg -Name $WebviewName
    if ($null -eq $go) {
        Emit ([ordered]@{ ev = "app_gone"; ts = Stamp; note = "process $AppName disappeared - stability run ends here" })
        $errCount++
        break
    }
    $wall = ((Get-Date) - $prevAt).TotalSeconds
    if ($wall -gt 0 -and $prevGo) {
        $rec.go_cpu_pct_1core = [math]::Round((($go.cpu_s - $prevGo.cpu_s) / $wall) * 100, 2)
        if ($wv -and $prevWv) { $rec.webview2_cpu_pct_1core = [math]::Round((($wv.cpu_s - $prevWv.cpu_s) / $wall) * 100, 2) }
        else { $rec.webview2_cpu_pct_1core = $null }
    } else { $rec.go_cpu_pct_1core = $null; $rec.webview2_cpu_pct_1core = $null }
    $rec.uptime_s        = [math]::Round(((Get-Date) - $procStart).TotalSeconds)
    $rec.go_cpu_total_s  = $go.cpu_s
    $rec.ws_mb           = $go.ws_mb
    $rec.private_mb      = $go.pm_mb
    $rec.handles         = $go.handles
    $rec.threads         = $go.threads
    $rec.webview2        = if ($wv) { [ordered]@{ count=$wv.count; ws_mb=$wv.ws_mb; pm_mb=$wv.pm_mb; handles=$wv.handles; threads=$wv.threads } } else { $null }
    $prevGo = $go; $prevWv = $wv; $prevAt = Get-Date

    # -- Go runtime metrics (debug endpoint, optional) ------------------------
    if ($debugAvail) {
        $d = Try-Json "$ApiBase/api/v1/debug/stats" 5
        if ($d.ok) {
            # debug endpoint emits heap_alloc/heap_sys in BYTES (debug.go); convert to MB here.
            $rec.go_heap_alloc_mb = if ($null -ne $d.data.heap_alloc) { [math]::Round($d.data.heap_alloc / 1MB, 2) } else { $null }
            $rec.go_heap_sys_mb   = if ($null -ne $d.data.heap_sys)   { [math]::Round($d.data.heap_sys / 1MB, 2) }   else { $null }
            $rec.goroutines       = $d.data.goroutines
            $rec.sse_clients_app  = $d.data.sse_clients
        } else { $rec.go_heap_alloc_mb = $null; $rec.goroutines = $null; $tickErrs += "debug:$(($d.err | Out-String).Trim())" }
    } else { $rec.go_heap_alloc_mb = $null; $rec.goroutines = $null }

    # -- SSE / TCP connections ------------------------------------------------
    try {
        $conns = @(Get-NetTCPConnection -LocalPort $apiPort -State Established -ErrorAction Stop)
        $rec.sse_conns = $conns.Count
    } catch { $rec.sse_conns = $null; $tickErrs += "tcp:$_" }

    # -- DB / WAL sizes ---------------------------------------------------------
    try { $rec.db_mb  = if (Test-Path $dbPath)  { [math]::Round((Get-Item $dbPath).Length / 1MB, 2) }  else { $null } } catch { $rec.db_mb = $null; $tickErrs += "db:$_" }
    try { $rec.wal_mb = if (Test-Path $walPath) { [math]::Round((Get-Item $walPath).Length / 1MB, 2) } else { $null } } catch { $rec.wal_mb = $null; $tickErrs += "wal:$_" }

    # -- API-derived metrics ------------------------------------------------------
    $sys = Try-Json "$ApiBase/api/v1/system"
    if ($sys.ok) {
        $st = $sys.data.system.status
        $rec.collect_samples = $st.samples
        $rec.nvml_available  = $st.nvml_available
        $rec.cpu_ok          = $st.cpu_ok
        $rec.mem_ok          = $st.mem_ok
        $rec.hw_last_error   = $st.last_error
    } else { $rec.collect_samples = $null; $rec.nvml_available = $null; $tickErrs += "system:$(($sys.err | Out-String).Trim())" }

    $us = Try-Json "$ApiBase/api/v1/usage/status"
    if ($us.ok) {
        $u = $us.data
        $rec.recorded_requests = $u.engine.recorded_requests
        $errs = @()
        if ($u.collector.last_error)  { $errs += "collector:$($u.collector.last_error)" }
        if ($u.channel_a.last_error)  { $errs += "channel_a:$($u.channel_a.last_error)" }
        if ($u.channel_b.last_error)  { $errs += "channel_b:$($u.channel_b.last_error)" }
        $rec.collect_error_count = $errs.Count
        $rec.collect_errors = $errs
        $rec.engine_connected = $u.collector.connected
    } else { $rec.recorded_requests = $null; $rec.collect_error_count = $null; $tickErrs += "usage_status:$(($us.err | Out-String).Trim())" }

    $ov = Try-Json "$ApiBase/api/v1/overview"
    if ($ov.ok) {
        $rec.engine_online    = $ov.data.engine.online
        $rec.engine_uptime_s  = $ov.data.engine.uptime_s
        $rec.live_state       = $ov.data.live.state
        $rec.today_requests   = $ov.data.today.request_count
    } else { $rec.engine_online = $null; $tickErrs += "overview:$(($ov.err | Out-String).Trim())" }

    # -- HTTP latency (health endpoint, curl timing) ------------------------------
    $curl = "C:\Windows\System32\curl.exe"
    if (-not (Test-Path $curl)) { $curl = "curl" }
    try {
        $t = & $curl -s -o NUL -w "%{time_total}" -m 8 "$ApiBase/api/v1/health" 2>$null
        $rec.http_ms = [math]::Round([double]$t * 1000, 1)
    } catch { $rec.http_ms = $null; $tickErrs += "curl:$_" }

    $rec.tick_errs = $tickErrs
    if ($tickErrs.Count -gt 0) { $errCount++ }
    Emit $rec
    $sampleCount++

    # -- sleep until next tick ----------------------------------------------------
    $elapsed = ((Get-Date) - $tickStart).TotalSeconds
    $sleep = [math]::Max(1, $IntervalSec - $elapsed)
    Start-Sleep -Seconds $sleep
}

Emit @{ ev = "end"; ts = Stamp; samples = $sampleCount; ticks_with_errors = $errCount; note = "run window elapsed" }
Write-Host "STABILITY DONE $(Stamp) samples=$sampleCount -> $OutFile"