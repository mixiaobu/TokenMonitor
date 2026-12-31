# v104-measure.ps1 - TokenMonitor resource sampler (Agent E, v1.0.4 verification).
#
# Samples one process and writes CSV rows:
#   timestamp,pid,cpu_s,private_bytes,working_set,handles,threads,goroutines,heap
# cpu_s is the CPU-seconds DELTA between consecutive samples (two-sample diff).
# goroutines/heap come from GET /api/v1/debug/runtime (-1 when unavailable,
# e.g. a v1.0.3 binary without the endpoint).
#
# Usage (single sample, 2s internal CPU delta):
#   powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v104-measure.ps1 -Port 9191
# Continuous sampling:
#   ... -File scripts\v104-measure.ps1 -Port 9197 -Minutes 30 -IntervalSec 30 -OutFile out.csv
param(
    [int]$ProcessId = 0,
    [int]$Port = 9191,
    [int]$Minutes = 0,
    [int]$IntervalSec = 5,
    [string]$OutFile = ''
)
$ErrorActionPreference = 'Continue'

function Resolve-TokenMonitorPid([int]$explicitPid, [int]$port) {
    if ($explicitPid -gt 0) { return $explicitPid }
    $conn = Get-NetTCPConnection -LocalPort $port -State Listen -ErrorAction SilentlyContinue |
        Select-Object -First 1
    if ($conn) { return [int]$conn.OwningProcess }
    $procs = Get-Process -Name TokenMonitor -ErrorAction SilentlyContinue
    if ($procs) { return [int]$procs[0].Id }
    return 0
}

function Get-ProcSample([int]$procId) {
    $p = Get-Process -Id $procId -ErrorAction SilentlyContinue
    if (-not $p) { return $null }
    [pscustomobject]@{
        cpu_total_s   = [math]::Round($p.TotalProcessorTime.TotalSeconds, 3)
        private_bytes = [int64]$p.PrivateMemorySize64
        working_set   = [int64]$p.WorkingSet64
        handles       = [int]$p.HandleCount
        threads       = [int]$p.Threads.Count
    }
}

function Get-DebugRuntime([int]$port) {
    try {
        $r = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/debug/runtime" -f $port) -TimeoutSec 5
        return @{ goroutines = [int]$r.goroutines; heap_bytes = [int64]$r.heap_alloc_bytes }
    } catch {
        return @{ goroutines = -1; heap_bytes = -1 }
    }
}

$pid_ = Resolve-TokenMonitorPid $ProcessId $Port
if ($pid_ -eq 0) { Write-Host "ERROR: no TokenMonitor process found (port $Port)"; exit 1 }
Write-Host "Sampling PID $pid_ (port $Port)"

$header = 'timestamp,pid,cpu_s,private_bytes,working_set,handles,threads,goroutines,heap'
$prev = Get-ProcSample $pid_
if (-not $prev) { Write-Host "ERROR: PID $pid_ not reachable"; exit 1 }

if ($OutFile -ne '') {
    $dir = Split-Path -Parent $OutFile
    if ($dir -and -not (Test-Path $dir)) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
    if (-not (Test-Path $OutFile)) { $header | Out-File $OutFile -Encoding ascii }
}

function Emit-Row([int]$procId, $sample, $cpuDelta, $dbg) {
    $row = ('{0},{1},{2},{3},{4},{5},{6},{7},{8}' -f `
        (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $procId, $cpuDelta, `
        $sample.private_bytes, $sample.working_set, $sample.handles, $sample.threads, `
        $dbg.goroutines, $dbg.heap_bytes)
    if ($script:OutFile -ne '') { $row | Out-File $script:OutFile -Append -Encoding ascii }
    Write-Host $row
}

if ($Minutes -le 0) {
    # Single sample: internal 2s delta to derive cpu_s.
    Start-Sleep -Seconds 2
    $cur = Get-ProcSample $pid_
    if (-not $cur) { Write-Host "ERROR: process exited mid-sample"; exit 1 }
    $cpu = [math]::Round($cur.cpu_total_s - $prev.cpu_total_s, 3)
    Emit-Row $pid_ $cur $cpu (Get-DebugRuntime $Port)
    exit 0
}

$deadline = (Get-Date).AddMinutes($Minutes)
while ((Get-Date) -lt $deadline) {
    Start-Sleep -Seconds $IntervalSec
    $cur = Get-ProcSample $pid_
    if (-not $cur) { Write-Host "WARN: PID $pid_ gone, stopping"; break }
    $cpu = [math]::Round($cur.cpu_total_s - $prev.cpu_total_s, 3)
    Emit-Row $pid_ $cur $cpu (Get-DebugRuntime $Port)
    $prev = $cur
}
Write-Host "DONE $($OutFile)"