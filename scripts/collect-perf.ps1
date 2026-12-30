# collect-perf.ps1 — Agent F performance evidence (PHASE4-PERF, freeze §17 refs).
# Measures against the RUNNING app (http://127.0.0.1:9191, real mode):
#   A. baseline process stats (TokenMonitor + WebView2), tick cadence/drift,
#      SSE frame sizes, V100 core-clock 0-rate
#   B. SSE client scaling 1/3/5 (TokenMonitor CPU% + per-client event counts)
#   C. interval hot-swap 500/2000/5000 ms (tick cadence follows; ring kept)
# Restores hardware_interval_ms=2000 at the end. Writes docs/evidence/perf-*.json.
$ErrorActionPreference = "Continue"
$root = Split-Path -Parent $PSScriptRoot
$ev = Join-Path $root "docs\evidence"
New-Item -ItemType Directory -Force -Path $ev | Out-Null
$api = "http://127.0.0.1:9191"
$curl = "C:\Windows\System32\curl.exe"
if (-not (Test-Path $curl)) { $curl = "curl" }

function Stamp { (Get-Date).ToString("yyyy-MM-dd HH:mm:ss") }
function Get-ProcStats {
    param([string]$Name)
    $ps = @(Get-Process -Name $Name -ErrorAction SilentlyContinue)
    if ($ps.Count -eq 0) { return $null }
    [ordered]@{
        count   = $ps.Count
        cpu_s   = [math]::Round((($ps | ForEach-Object { $_.TotalProcessorTime.TotalSeconds } | Measure-Object -Sum).Sum), 3)
        ws_mb   = [math]::Round((($ps | Measure-Object WorkingSet64 -Sum).Sum) / 1MB, 1)
        pm_mb   = [math]::Round((($ps | Measure-Object PagedMemorySize64 -Sum).Sum) / 1MB, 1)
        handles = ($ps | Measure-Object Handles -Sum).Sum
        threads = ($ps | ForEach-Object { $_.Threads.Count } | Measure-Object -Sum).Sum
    }
}
function CpuPctOfOneCore {
    param($Before, $Seconds)
    $after = Get-ProcStats -Name "TokenMonitor"
    if ($null -eq $after) { return $null }
    [math]::Round((($after.cpu_s - $Before.cpu_s) / $Seconds) * 100, 2)
}
function Set-HwInterval {
    param([int]$Ms)
    $body = @{ collection = @{ hardware_interval_ms = $Ms } } | ConvertTo-Json -Depth 4
    Invoke-RestMethod -Uri "$api/api/v1/settings" -Method Put -ContentType "application/json" -Body $body -TimeoutSec 10 | Out-Null
}
function Get-HistoryDeltas {
    param([string]$Metric, [string]$Window)
    $r = Invoke-RestMethod -Uri "$api/api/v1/system/history?metric=$Metric&window=$Window&gpu=0" -TimeoutSec 10
    $ts = @($r.points | ForEach-Object { $_.ts })
    # measure CURRENT cadence: only the most recent 8 points (older points from a
    # previous interval phase would otherwise skew the average)
    if ($ts.Count -gt 8) { $ts = $ts[($ts.Count-8)..($ts.Count-1)] }
    if ($ts.Count -lt 2) { return $null }
    $d = @(); for ($i = 1; $i -lt $ts.Count; $i++) { $d += ($ts[$i] - $ts[$i-1]) }
    $stat = $d | Measure-Object -Average -Minimum -Maximum
    [ordered]@{ n = $ts.Count; avg_ms = [math]::Round($stat.Average,1); min_ms = $stat.Minimum; max_ms = $stat.Maximum; first_ts = $ts[0]; last_ts = $ts[-1] }
}

$perf = [ordered]@{ started_at = Stamp; notes = @() }

# ============================ A. BASELINE ==================================
"A: baseline (no SSE clients, interval 2000ms) @ $(Stamp)"
$tm0 = Get-ProcStats -Name "TokenMonitor"
$we0 = Get-ProcStats -Name "msedgewebview2"
$restSamples = @()
$t0 = Get-Date
while (((Get-Date) - $t0).TotalSeconds -lt 20) {
    try {
        $s = (Invoke-RestMethod -Uri "$api/api/v1/system" -TimeoutSec 5).system
        $restSamples += [ordered]@{ at = Stamp; collected_at = $s.collected_at; samples = $s.status.samples; v100_core_mhz = $s.gpus[0].core_clock_mhz; v100_util = $s.gpus[0].util; v100_power = $s.gpus[0].power_w }
    } catch { $perf.notes += "REST sample failed: $_" }
    Start-Sleep -Milliseconds 2000
}
$t1 = Get-Date
$tm1 = Get-ProcStats -Name "TokenMonitor"
$we1 = Get-ProcStats -Name "msedgewebview2"
$el = ((Get-Date) - $t0).TotalSeconds
$perf.baseline = [ordered]@{
    window_s          = [math]::Round($el,1)
    tokenmonitor_cpu_pct_one_core = if ($tm0 -and $tm1) { [math]::Round((($tm1.cpu_s-$tm0.cpu_s)/$el)*100,2) } else { $null }
    tokenmonitor_start = $tm0; tokenmonitor_end = $tm1
    webview2_start    = $we0;  webview2_end = $we1
    rest_samples      = $restSamples
    tick_cadence_2000 = Get-HistoryDeltas -Metric "cpu" -Window "5m"
}
# V100 core-clock zero rate from the 10 samples above
$zeros = @($restSamples | Where-Object { $_.v100_core_mhz -eq 0 }).Count
$perf.baseline.v100_core_clock_zero_rate = "$zeros/$($restSamples.Count) samples read 0 MHz"

# SSE single client: capture 10s, measure frame sizes
$sseFile = Join-Path $ev "sse-1client.txt"
& $curl -sN --max-time 10 "$api/api/v1/events" -o $sseFile 2>$null
$raw = Get-Content $sseFile -Raw
$frames = [regex]::Matches($raw, "event: (\w+)\r?\ndata: ([^\n]*)")
$byType = @{}
$sizes = @()
foreach ($m in $frames) {
    $t = $m.Groups[1].Value
    $len = $m.Groups[0].Value.Length
    if (-not $byType.ContainsKey($t)) { $byType[$t] = @{ count = 0; total_bytes = 0 } }
    $byType[$t].count++; $byType[$t].total_bytes += $len
    if ($t -eq "system") { $sizes += $len }
}
$perf.baseline.sse_10s = [ordered]@{
    total_capture_bytes = $raw.Length
    events_by_type = $byType
    system_event_bytes_min = ($sizes | Measure-Object -Minimum).Minimum
    system_event_bytes_max = ($sizes | Measure-Object -Maximum).Maximum
    system_event_bytes_avg = if ($sizes.Count) { [math]::Round(($sizes | Measure-Object -Average).Average,1) } else { $null }
}

# ===================== B. CLIENT SCALING 1/3/5 ==============================
"B: SSE client scaling @ $(Stamp)"
$perf.clients = @()
foreach ($n in 1,3,5) {
    $files = @()
    $procs = @()
    for ($i = 1; $i -le $n; $i++) {
        $f = Join-Path $ev "sse-client$i.txt"
        $files += $f
        $procs += Start-Process -FilePath $curl -ArgumentList @("-sN","--max-time","14","$api/api/v1/events","-o",$f) -PassThru -WindowStyle Hidden
    }
    Start-Sleep -Seconds 2 # let clients connect
    $b = Get-ProcStats -Name "TokenMonitor"
    $tb = Get-Date
    Start-Sleep -Seconds 10
    $a = Get-ProcStats -Name "TokenMonitor"
    $ela = ((Get-Date) - $tb).TotalSeconds
    $procs | Wait-Process -Timeout 8 -ErrorAction SilentlyContinue
    $counts = @()
    foreach ($f in $files) {
        if (Test-Path $f) {
            $c = ([regex]::Matches((Get-Content $f -Raw), "event: system")).Count
            $counts += $c
        } else { $counts += -1 }
    }
    $perf.clients += [ordered]@{
        clients = $n
        window_s = [math]::Round($ela,1)
        tokenmonitor_cpu_pct_one_core = if ($b -and $a) { [math]::Round((($a.cpu_s-$b.cpu_s)/$ela)*100,2) } else { $null }
        tokenmonitor_ws_mb = if ($a) { $a.ws_mb } else { $null }
        system_events_per_client = $counts
    }
    "  $n clients: cpu%=$(($perf.clients[-1]).tokenmonitor_cpu_pct_one_core) events=$($counts -join ',')"
    Start-Sleep -Seconds 2
}

# ================= C. INTERVAL HOT-SWAP 500/2000/5000 =======================
"C: interval hot-swap @ $(Stamp)"
$perf.intervals = @()
foreach ($ms in 500, 5000, 2000) {
    Set-HwInterval -Ms $ms
    $wait = switch ($ms) { 500 { 12 } 5000 { 40 } default { 16 } }
    Start-Sleep -Seconds $wait
    $d = Get-HistoryDeltas -Metric "cpu" -Window "5m"
    $st = (Invoke-RestMethod -Uri "$api/api/v1/system" -TimeoutSec 5).system
    $b = Get-ProcStats -Name "TokenMonitor"
    Start-Sleep -Seconds 8
    $a = Get-ProcStats -Name "TokenMonitor"
    $ela = 8.0
    $perf.intervals += [ordered]@{
        hardware_interval_ms = $ms
        status_interval_ms   = $st.status.interval_ms
        history_deltas       = $d
        tokenmonitor_cpu_pct_one_core_8s = if ($b -and $a) { [math]::Round((($a.cpu_s-$b.cpu_s)/$ela)*100,2) } else { $null }
        samples_after        = $st.status.samples
    }
    "  interval=${ms}ms -> deltas avg=$(($d.avg_ms))ms samples=$(($perf.intervals[-1]).samples_after)"
}
$perf.ended_at = Stamp
$perf | ConvertTo-Json -Depth 10 | Set-Content -Encoding utf8 (Join-Path $ev "perf.json")
Write-Host "PERF DONE $(Stamp) -> docs\evidence\perf.json"
