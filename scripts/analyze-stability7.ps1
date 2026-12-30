# analyze-stability7.ps1 — Phase 7 stability log analyzer.
# Reads the JSON-lines log written by stability-monitor.ps1 and reports, per key
# metric: first/last/min/max/mean plus a least-squares slope (units/hour) so a
# plateau (slope ~ 0) is distinguished from a leak (sustained positive slope).
# Usage: powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\analyze-stability7.ps1 [-LogFile <path>]
param(
    [string]$LogFile = "docs\evidence\stability-phase7.log"
)
$ErrorActionPreference = "Continue"
$root = Split-Path -Parent $PSScriptRoot
if (-not [System.IO.Path]::IsPathRooted($LogFile)) { $LogFile = Join-Path $root $LogFile }
if (-not (Test-Path $LogFile)) { Write-Host "LOG NOT FOUND: $LogFile"; exit 2 }

$utf8 = New-Object System.Text.UTF8Encoding($false)
$lines = [System.IO.File]::ReadAllLines($LogFile, $utf8) | Where-Object { $_.Trim() }
$recs = @()
$appGone = 0
$startRec = $null
$endRec = $null
foreach ($ln in $lines) {
    try { $o = $ln | ConvertFrom-Json } catch { continue }
    if ($o.ev -eq 'app_gone') { $appGone++; continue }
    if ($o.ev -eq 'start') { $startRec = $o; continue }
    if ($o.ev -eq 'end')   { $endRec = $o; continue }
    if ($o.PSObject.Properties['epoch']) { $recs += $o }
}
if ($recs.Count -eq 0) { Write-Host "no metric samples parsed"; exit 3 }

$recs = $recs | Sort-Object epoch
$first = $recs[0]; $last = $recs[$recs.Count - 1]
$spanMin = [math]::Round((($last.epoch - $first.epoch)) / 60.0, 1)

Write-Host "=== PHASE 7 STABILITY ANALYSIS ==="
Write-Host ("Log            : {0}" -f $LogFile)
if ($startRec) { Write-Host ("App PID        : {0}  exe={1}" -f $startRec.pid, $startRec.exe) }
Write-Host ("Samples        : {0}  span={1} min  first={2}  last={3}" -f $recs.Count, $spanMin, $first.ts, $last.ts)
Write-Host ("app_gone events: {0}" -f $appGone)
if ($endRec) { Write-Host ("end event      : samples={0} ticks_with_errors={1}" -f $endRec.samples, $endRec.ticks_with_errors) }
Write-Host ""

# Least-squares slope (y per hour) over (epoch, value) pairs; nulls skipped.
function SlopePerHour($pairs) {
    $n = $pairs.Count
    if ($n -lt 2) { return $null }
    $sx = 0.0; $sy = 0.0; $sxx = 0.0; $sxy = 0.0
    foreach ($p in $pairs) {
        $x = $p.x; $y = $p.y
        $sx += $x; $sy += $y; $sxx += $x * $x; $sxy += $x * $y
    }
    $den = ($n * $sxx) - ($sx * $sx)
    if ([math]::Abs($den) -lt 1e-9) { return $null }
    $slopePerSec = (($n * $sxy) - ($sx * $sy)) / $den
    return [math]::Round($slopePerSec * 3600.0, 4)
}
function Stat($name, $metric, [scriptblock]$transform) {
    $vals = @()
    foreach ($r in $recs) {
        $v = $r.$metric
        if ($null -ne $v) {
            if ($transform) { $v = & $transform $r }
            if ($null -ne $v) { $vals += [pscustomobject]@{ x = [double]$r.epoch; y = [double]$v } }
        }
    }
    if ($vals.Count -eq 0) { Write-Host ("{0,-22}: (no data)" -f $name); return }
    $ys = $vals | ForEach-Object { $_.y }
    $min = ($ys | Measure-Object -Minimum).Minimum
    $max = ($ys | Measure-Object -Maximum).Maximum
    $avg = [math]::Round(($ys | Measure-Object -Average).Average, 2)
    $firstY = [math]::Round($vals[0].y, 2); $lastY = [math]::Round($vals[-1].y, 2)
    $slope = SlopePerHour $vals
    $slopeStr = if ($null -ne $slope) { ("{0:+0.###;-0.###;0}" -f $slope) } else { "n/a" }
    Write-Host ("{0,-22}: first={1} last={2} min={3} max={4} avg={5}  slope={6}/h  n={7}" -f $name, $firstY, $lastY, [math]::Round($min,2), [math]::Round($max,2), $avg, $slopeStr, $vals.Count)
}

Write-Host "--- MEMORY / RUNTIME (trend = leak detector) ---"
Stat "ws_mb (working set)"      "ws_mb" $null
Stat "private_mb"               "private_mb" $null
Stat "go_heap_alloc_mb"         "go_heap_alloc_mb" $null
Stat "go_heap_sys_mb"           "go_heap_sys_mb" $null
Stat "goroutines"               "goroutines" $null
Stat "handles"                  "handles" $null
Stat "threads"                  "threads" $null
Stat "webview2_ws_mb"           "webview2" { param($r) if ($r.webview2) { $r.webview2.ws_mb } else { $null } }
Write-Host ""
Write-Host "--- CONNECTIONS / STORAGE ---"
Stat "sse_conns (TCP estab)"    "sse_conns" $null
Stat "sse_clients_app"          "sse_clients_app" $null
Stat "db_mb"                    "db_mb" $null
Stat "wal_mb"                   "wal_mb" $null
Write-Host ""
Write-Host "--- CPU / LATENCY / COUNTERS ---"
Stat "go_cpu_pct_1core"         "go_cpu_pct_1core" $null
Stat "webview2_cpu_pct_1core"   "webview2_cpu_pct_1core" $null
Stat "http_ms"                  "http_ms" $null
Stat "collect_samples"          "collect_samples" $null
Stat "recorded_requests"        "recorded_requests" $null
Write-Host ""
Write-Host "--- HEALTH / COVERAGE ---"
$errTicks = @($recs | Where-Object { $_.collect_error_count -and $_.collect_error_count -gt 0 })
$maxErr = if ($recs.collect_error_count) { ($recs.collect_error_count | Measure-Object -Maximum).Maximum } else { 0 }
$online = @($recs | Where-Object { $_.engine_online -eq $true }).Count
$nvmlOk = @($recs | Where-Object { $_.nvml_available -eq $true }).Count
$cpuOk  = @($recs | Where-Object { $_.cpu_ok -eq $true }).Count
$memOk  = @($recs | Where-Object { $_.mem_ok -eq $true }).Count
$hwErr  = @($recs | Where-Object { $_.hw_last_error }).Count
Write-Host ("collect_error_count : max={0}  ticks>0={1}/{2}" -f $maxErr, $errTicks.Count, $recs.Count)
Write-Host ("engine_online       : {0}/{1} ({2}%)" -f $online, $recs.Count, [math]::Round(100*$online/$recs.Count,1))
Write-Host ("nvml_available      : {0}/{1}" -f $nvmlOk, $recs.Count)
Write-Host ("cpu_ok / mem_ok     : {0}/{1}  /  {2}/{3}" -f $cpuOk, $recs.Count, $memOk, $recs.Count)
Write-Host ("hw_last_error set   : {0} ticks" -f $hwErr)
$liveStates = ($recs | Where-Object { $_.live_state } | Group-Object live_state | ForEach-Object { "$($_.Name)=$($_.Count)" }) -join ", "
Write-Host ("live_state coverage : {0}" -f $liveStates)
if ($errTicks.Count -gt 0) {
    Write-Host ""
    Write-Host "--- ERROR TICK DETAIL (first 5) ---"
    $errTicks | Select-Object -First 5 | ForEach-Object {
        Write-Host ("  {0} err={1} errs={2}" -f $_.ts, $_.collect_error_count, ($_.collect_errors -join "; "))
    }
}
Write-Host ""
Write-Host "=== END ANALYSIS ==="