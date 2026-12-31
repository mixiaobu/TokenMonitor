# v104-cycle.ps1 - hide/show cycle stress for TokenMonitor (Agent E, v1.0.4).
#
# Drives N hide -> show cycles through POST /api/v1/debug/window (no mouse),
# measuring process + WebView2 subtree resources and goroutines/heap before
# and after, then printing the growth deltas. Requires a v1.0.4 build with
# the runtime debug endpoints wired (Agent B's WindowControl injection).
#
# Usage:
#   powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v104-cycle.ps1 `
#       -Port 9197 -Cycles 100 -SleepSec 1 -OutFile shots\v104-verify\cycle-100.csv
param(
    [int]$Cycles = 100,
    [int]$SleepSec = 1,
    [int]$Port = 9197,
    [string]$OutFile = ''
)
$ErrorActionPreference = 'Continue'

function Resolve-TokenMonitorPid([int]$port) {
    $conn = Get-NetTCPConnection -LocalPort $port -State Listen -ErrorAction SilentlyContinue |
        Select-Object -First 1
    if ($conn) { return [int]$conn.OwningProcess }
    $procs = Get-Process -Name TokenMonitor -ErrorAction SilentlyContinue
    if ($procs) { return [int]$procs[0].Id }
    return 0
}

# WebView2 subtree: every msedgewebview2.exe whose parent chain contains the
# TokenMonitor PID. Sums working set / private bytes / handles / threads.
function Get-WebView2Tree([int]$rootPid) {
    $all = Get-CimInstance Win32_Process -Filter "Name='msedgewebview2.exe'" -ErrorAction SilentlyContinue
    if (-not $all) { return @{ count = 0; working_set = 0; private_bytes = 0; handles = 0; threads = 0 } }
    $byId = @{}
    foreach ($p in $all) { $byId[[int]$p.ProcessId] = $p }
    $parentOf = @{}
    foreach ($p in $all) { $parentOf[[int]$p.ProcessId] = [int]$p.ParentProcessId }
    # TokenMonitor.exe processes may sit between WebView2 processes and the
    # root PID (launcher chains); map their parents too so the walk continues.
    $tmParents = @{}
    foreach ($p in (Get-CimInstance Win32_Process -Filter "Name='TokenMonitor.exe'" -ErrorAction SilentlyContinue)) {
        $tmParents[[int]$p.ProcessId] = [int]$p.ParentProcessId
    }
    $descendants = @()
    foreach ($wid in $byId.Keys) {
        $cur = $wid
        $hop = 0
        while ($hop -lt 16) {
            if ($cur -eq $rootPid) { $descendants += $byId[$wid]; break }
            if ($parentOf.ContainsKey($cur)) { $cur = $parentOf[$cur] }
            elseif ($tmParents.ContainsKey($cur)) { $cur = $tmParents[$cur] }
            else { break }
            $hop++
        }
    }
    $ws = 0; $pb = 0; $hd = 0; $th = 0
    foreach ($d in $descendants) {
        $ws += [int64]$d.WorkingSetSize
        $pb += [int64]$d.PrivatePageCount
        $hd += [int]$d.HandleCount
        $th += [int]$d.ThreadCount
    }
    return @{ count = $descendants.Count; working_set = $ws; private_bytes = $pb; handles = $hd; threads = $th }
}

function Get-FullSnapshot([int]$procId, [int]$port) {
    $p = Get-Process -Id $procId -ErrorAction SilentlyContinue
    $dbg = $null
    try {
        $r = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/debug/runtime" -f $port) -TimeoutSec 5
        $dbg = @{ goroutines = [int]$r.goroutines; heap_bytes = [int64]$r.heap_alloc_bytes }
    } catch { $dbg = @{ goroutines = -1; heap_bytes = -1 } }
    $wv = Get-WebView2Tree $procId
    return [pscustomobject]@{
        cpu_total_s   = if ($p) { [math]::Round($p.TotalProcessorTime.TotalSeconds, 3) } else { -1 }
        private_bytes = if ($p) { [int64]$p.PrivateMemorySize64 } else { -1 }
        working_set   = if ($p) { [int64]$p.WorkingSet64 } else { -1 }
        handles       = if ($p) { [int]$p.HandleCount } else { -1 }
        threads       = if ($p) { [int]$p.Threads.Count } else { -1 }
        goroutines    = $dbg.goroutines
        heap_bytes    = $dbg.heap_bytes
        wv_count      = $wv.count
        wv_working_set = $wv.working_set
        wv_private_bytes = $wv.private_bytes
        wv_handles    = $wv.handles
        wv_threads    = $wv.threads
    }
}

function Invoke-WindowAction([int]$port, [string]$action) {
    try {
        $r = Invoke-RestMethod -Method Post -Uri ("http://127.0.0.1:{0}/api/v1/debug/window" -f $port) `
            -ContentType 'application/json' -Body ('{"action":"' + $action + '"}') -TimeoutSec 5
        return [bool]$r.ok
    } catch {
        Write-Host ("WARN: POST {0} failed: {1}" -f $action, $_.Exception.Message)
        return $false
    }
}

$procId = Resolve-TokenMonitorPid $Port
if ($procId -eq 0) { Write-Host "ERROR: no TokenMonitor process found (port $Port)"; exit 1 }
Write-Host ("Cycle stress: {0} cycles, PID {1}, port {2}, sleep {3}s" -f $Cycles, $procId, $Port, $SleepSec)

$before = Get-FullSnapshot $procId $Port
$failHide = 0; $failShow = 0
$sw = [Diagnostics.Stopwatch]::StartNew()
for ($i = 1; $i -le $Cycles; $i++) {
    if (-not (Invoke-WindowAction $Port 'hide')) { $failHide++ }
    Start-Sleep -Seconds $SleepSec
    if (-not (Invoke-WindowAction $Port 'show')) { $failShow++ }
    Start-Sleep -Seconds $SleepSec
    if ($i % 10 -eq 0 -or $i -eq $Cycles) {
        Write-Host ("  cycle {0}/{1} done ({2:N0}s elapsed)" -f $i, $Cycles, $sw.Elapsed.TotalSeconds)
    }
}
$sw.Stop()
$after = Get-FullSnapshot $procId $Port

function Show-Delta([string]$name, $b, $a) {
    # Double math: cpu_s deltas are sub-second and must not truncate to 0.
    $d = [double]$a - [double]$b
    Write-Host ("  {0,-16} before={1,-12} after={2,-12} delta={3}" -f $name, $b, $a, $d)
    return $d
}
Write-Host "Results (before -> after):"
$dCpu   = Show-Delta 'cpu_s'          $before.cpu_total_s     $after.cpu_total_s
$dPriv  = Show-Delta 'private_bytes'  $before.private_bytes   $after.private_bytes
$dWs    = Show-Delta 'working_set'    $before.working_set     $after.working_set
$dHand  = Show-Delta 'handles'        $before.handles         $after.handles
$dThr   = Show-Delta 'threads'        $before.threads         $after.threads
$dGor   = Show-Delta 'goroutines'     $before.goroutines      $after.goroutines
$dHeap  = Show-Delta 'heap_bytes'     $before.heap_bytes      $after.heap_bytes
$dWvN   = Show-Delta 'wv_count'       $before.wv_count        $after.wv_count
$dWvWs  = Show-Delta 'wv_working_set' $before.wv_working_set  $after.wv_working_set
$dWvPr  = Show-Delta 'wv_private'     $before.wv_private_bytes $after.wv_private_bytes
$dWvHd  = Show-Delta 'wv_handles'     $before.wv_handles      $after.wv_handles
$dWvThr = Show-Delta 'wv_threads'     $before.wv_threads      $after.wv_threads
Write-Host ("  hide failures={0} show failures={1} total_time_s={2:N1}" -f $failHide, $failShow, $sw.Elapsed.TotalSeconds)

if ($OutFile -ne '') {
    $dir = Split-Path -Parent $OutFile
    if ($dir -and -not (Test-Path $dir)) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
    $lines = @(
        'metric,before,after,delta',
        ("cpu_s,{0},{1},{2}" -f $before.cpu_total_s, $after.cpu_total_s, $dCpu),
        ("private_bytes,{0},{1},{2}" -f $before.private_bytes, $after.private_bytes, $dPriv),
        ("working_set,{0},{1},{2}" -f $before.working_set, $after.working_set, $dWs),
        ("handles,{0},{1},{2}" -f $before.handles, $after.handles, $dHand),
        ("threads,{0},{1},{2}" -f $before.threads, $after.threads, $dThr),
        ("goroutines,{0},{1},{2}" -f $before.goroutines, $after.goroutines, $dGor),
        ("heap_bytes,{0},{1},{2}" -f $before.heap_bytes, $after.heap_bytes, $dHeap),
        ("wv_count,{0},{1},{2}" -f $before.wv_count, $after.wv_count, $dWvN),
        ("wv_working_set,{0},{1},{2}" -f $before.wv_working_set, $after.wv_working_set, $dWvWs),
        ("wv_private_bytes,{0},{1},{2}" -f $before.wv_private_bytes, $after.wv_private_bytes, $dWvPr),
        ("wv_handles,{0},{1},{2}" -f $before.wv_handles, $after.wv_handles, $dWvHd),
        ("wv_threads,{0},{1},{2}" -f $before.wv_threads, $after.wv_threads, $dWvThr),
        ("cycles,{0},hide_fail={1},show_fail={2},elapsed_s={3:N1}" -f $Cycles, $failHide, $failShow, $sw.Elapsed.TotalSeconds)
    )
    $lines | Out-File $OutFile -Encoding ascii
    Write-Host "CSV written: $OutFile"
}