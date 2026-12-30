# perf-process.ps1 — Agent F task-4 process resource sampler.
# Samples a target process's CPU%/WorkingSet/PrivateBytes/Handles/Threads once
# per second for N seconds. Run once while idle (baseline) and once while an
# HTTP load generator is running (load). Writes JSON evidence.
#
# Usage: pwsh -File perf-process.ps1 -TargetPid <pid> -Seconds <n> -Label <baseline|load> -Out <path>
param(
    [Parameter(Mandatory=$true)][int]$TargetPid,
    [Parameter(Mandatory=$true)][int]$Seconds,
    [string]$Label = "sample",
    [string]$Out = ""
)
$ErrorActionPreference = "Continue"
$root = Split-Path -Parent $PSScriptRoot
if (-not $Out) { $Out = Join-Path $root "docs\evidence\perf\perf-process-$Label.json" }
if (-not [System.IO.Path]::IsPathRooted($Out)) { $Out = Join-Path $root $Out }
New-Item -ItemType Directory -Force -Path (Split-Path -Parent $Out) | Out-Null

function Get-Snap {
    param([int]$Pid_)
    $p = Get-Process -Id $Pid_ -ErrorAction SilentlyContinue
    if ($null -eq $p) { return $null }
    [ordered]@{
        t        = (Get-Date).ToString("HH:mm:ss")
        cpu_s    = [math]::Round($p.TotalProcessorTime.TotalSeconds, 3)
        ws_mb    = [math]::Round($p.WorkingSet64 / 1MB, 1)
        pb_mb    = [math]::Round($p.PrivateMemorySize64 / 1MB, 1)
        handles  = $p.HandleCount
        threads  = $p.Threads.Count
    }
}

$samples = @()
$prev = Get-Snap $TargetPid
$prevT = Get-Date
if ($null -eq $prev) { Write-Host "PID $TargetPid not found"; exit 1 }
$t0 = Get-Date
while (((Get-Date) - $t0).TotalSeconds -lt $Seconds) {
    Start-Sleep -Milliseconds 1000
    $cur = Get-Snap $TargetPid
    $curT = Get-Date
    if ($null -eq $cur) { break }
    $dt = ($curT - $prevT).TotalSeconds
    $cpuPct = if ($dt -gt 0) { [math]::Round((($cur.cpu_s - $prev.cpu_s) / $dt) * 100, 2) } else { $null }
    $samples += [ordered]@{
        t = $cur.t; cpu_pct_one_core = $cpuPct; ws_mb = $cur.ws_mb; pb_mb = $cur.pb_mb; handles = $cur.handles; threads = $cur.threads
    }
    $prev = $cur; $prevT = $curT
}

function Stat-Max { param($arr, $prop) ($arr | ForEach-Object { $_.$prop } | Measure-Object -Maximum).Maximum }
function Stat-Avg { param($arr, $prop) $m = ($arr | ForEach-Object { $_.$prop } | Measure-Object -Average); [math]::Round($m.Average, 2) }

$report = [ordered]@{
    label      = $Label
    pid        = $TargetPid
    window_s   = $Seconds
    started_at = $t0.ToString("yyyy-MM-dd HH:mm:ss")
    samples    = $samples
    summary    = [ordered]@{
        n            = $samples.Count
        cpu_pct_avg  = Stat-Avg $samples "cpu_pct_one_core"
        cpu_pct_max  = Stat-Max $samples "cpu_pct_one_core"
        ws_mb_avg    = Stat-Avg $samples "ws_mb"
        ws_mb_max    = Stat-Max $samples "ws_mb"
        pb_mb_avg    = Stat-Avg $samples "pb_mb"
        pb_mb_max    = Stat-Max $samples "pb_mb"
        handles_min  = ($samples | ForEach-Object { $_.handles } | Measure-Object -Minimum).Minimum
        handles_max  = Stat-Max $samples "handles"
        threads_min  = ($samples | ForEach-Object { $_.threads } | Measure-Object -Minimum).Minimum
        threads_max  = Stat-Max $samples "threads"
    }
}
$json = $report | ConvertTo-Json -Depth 8
[System.IO.File]::WriteAllText($Out, $json)
Write-Host "PERF-PROC[$Label] DONE pid=$TargetPid n=$($report.summary.n) cpu_avg=$($report.summary.cpu_pct_avg)% ws_max=$($report.summary.ws_mb_max)MB pb_max=$($report.summary.pb_mb_max)MB handles=$($report.summary.handles_min)-$($report.summary.handles_max) -> $Out"