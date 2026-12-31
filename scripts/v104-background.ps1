# v104-background.ps1 - 30-minute background validation skeleton (Agent E, v1.0.4).
#
# Launches an isolated TokenMonitor instance (TM_INSTANCE suffix + temp APPDATA
# + isolated port), then samples every IntervalSec until Minutes elapse:
#   - HTTP health + overview.today activity (needs engine load to change)
#   - SSE liveness: ESTABLISHED count on the port (netstat) + sse_clients
#     from /api/v1/debug/stats (requires TOKENMONITOR_DEBUG=1, set here)
#   - process handles/threads/memory + WebView2 subtree memory
#   - goroutines/heap from /api/v1/debug/runtime
# Writes CSV rows and prints a growth summary. Fault tolerant: a failed
# sample is recorded as -1 fields, never aborts the run.
#
# Usage:
#   powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v104-background.ps1 `
#       -Minutes 30 -IntervalSec 30 -Port 9197 -OutFile shots\v104-verify\background-30m.csv
param(
    [int]$Minutes = 30,
    [int]$IntervalSec = 30,
    [int]$Port = 9197,
    [string]$Instance = 'v104bg',
    [string]$Exe = '',
    [string]$AppdataDir = '',
    [switch]$MinimizeAtStart,
    [string]$OutFile = ''
)
$ErrorActionPreference = 'Continue'

$repo = Split-Path -Parent $PSScriptRoot
if ($Exe -eq '') { $Exe = Join-Path $repo 'release\TokenMonitor.exe' }
if (-not (Test-Path $Exe)) { Write-Host "ERROR: exe not found: $Exe"; exit 1 }
if ($AppdataDir -eq '') { $AppdataDir = Join-Path $repo ("tmp\" + $Instance + "-appdata") }
if (-not (Test-Path $AppdataDir)) { New-Item -ItemType Directory -Force -Path $AppdataDir | Out-Null }

# Isolated config: copy-free minimal settings on our own port (no BOM).
# 层级必须是 <APPDATA>\TokenMonitor\config.json:应用 DataDir 会追加 \TokenMonitor,
# 写到父级会被忽略 → 回退默认配置(端口 9191)。
$configPath = Join-Path $AppdataDir 'TokenMonitor\config.json'
if (-not (Test-Path (Split-Path $configPath -Parent))) {
    New-Item -ItemType Directory -Force -Path (Split-Path $configPath -Parent) | Out-Null
}
if (-not (Test-Path $configPath)) {
    $cfg = @"
{
  "demo_mode": false,
  "engine": { "type": "basalt", "base_url": "http://127.0.0.1:9091", "api_key_set": false, "api_key_masked": "" },
  "collection": {
    "engine_interval_ms": 2000, "hardware_interval_ms": 2000, "slots_interval_ms": 2000,
    "request_retention_days": 30, "history_retention_days": 366
  },
  "network": { "lan_enabled": false, "port": $Port, "bind_address": "127.0.0.1" },
  "appearance": { "theme": "system" }
}
"@
    [System.IO.File]::WriteAllText($configPath, $cfg, (New-Object System.Text.UTF8Encoding($false)))
}

Add-Type -TypeDefinition @"
using System;using System.Runtime.InteropServices;
public class TMWin32 {
  [DllImport("user32.dll")] public static extern bool ShowWindow(IntPtr hWnd, int nCmdShow);
  [DllImport("user32.dll")] public static extern bool IsIconic(IntPtr hWnd);
}
"@

function Get-WebView2Memory([int]$rootPid) {
    $all = Get-CimInstance Win32_Process -Filter "Name='msedgewebview2.exe'" -ErrorAction SilentlyContinue
    if (-not $all) { return 0 }
    $parentOf = @{}; foreach ($p in $all) { $parentOf[[int]$p.ProcessId] = [int]$p.ParentProcessId }
    $tmParents = @{}
    foreach ($p in (Get-CimInstance Win32_Process -Filter "Name='TokenMonitor.exe'" -ErrorAction SilentlyContinue)) {
        $tmParents[[int]$p.ProcessId] = [int]$p.ParentProcessId
    }
    $ws = [int64]0
    foreach ($p in $all) {
        $cur = [int]$p.ProcessId; $hop = 0; $found = $false
        while ($hop -lt 16) {
            if ($cur -eq $rootPid) { $found = $true; break }
            if ($parentOf.ContainsKey($cur)) { $cur = $parentOf[$cur] }
            elseif ($tmParents.ContainsKey($cur)) { $cur = $tmParents[$cur] }
            else { break }
            $hop++
        }
        if ($found) { $ws += [int64]$p.WorkingSetSize }
    }
    return $ws
}

# --- launch -----------------------------------------------------------------
$env:TM_INSTANCE = $Instance
$env:APPDATA = $AppdataDir
$env:TOKENMONITOR_DEBUG = '1'
$proc = Start-Process -FilePath $Exe -PassThru `
    -RedirectStandardOutput (Join-Path $repo ("tmp\" + $Instance + "-inst.out")) `
    -RedirectStandardError (Join-Path $repo ("tmp\" + $Instance + "-inst.err"))
Write-Host ("Launched PID {0} (instance {1}, appdata {2}, port {3})" -f $proc.Id, $Instance, $AppdataDir, $Port)

$healthy = $false
for ($i = 0; $i -lt 60; $i++) {
    Start-Sleep -Seconds 1
    try {
        $h = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $Port) -TimeoutSec 3
        if ($h.status) { $healthy = $true; break }
    } catch { }
}
if (-not $healthy) { Write-Host "ERROR: health never came up on port $Port"; Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue; exit 1 }

if ($MinimizeAtStart) {
    $p = Get-Process -Id $proc.Id -ErrorAction SilentlyContinue
    if ($p -and $p.MainWindowHandle -ne [IntPtr]::Zero) {
        [TMWin32]::ShowWindow($p.MainWindowHandle, 6) | Out-Null  # SW_MINIMIZE
        Write-Host "Window minimized (SW_MINIMIZE)"
    }
}

# --- sampling loop ----------------------------------------------------------
$header = 'timestamp,health_ok,today_tokens,today_requests,today_changed,established,sse_clients,goroutines,heap_bytes,handles,threads,private_bytes,working_set,wv_working_set'
if ($OutFile -ne '') {
    $dir = Split-Path -Parent $OutFile
    if ($dir -and -not (Test-Path $dir)) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
    $header | Out-File $OutFile -Encoding ascii
}

$prevTokens = -1; $changedCount = 0
$deadline = (Get-Date).AddMinutes($Minutes)
$samples = 0; $errors = 0
while ((Get-Date) -lt $deadline) {
    Start-Sleep -Seconds $IntervalSec
    $row = New-Object System.Collections.Generic.List[string]
    $row.Add((Get-Date -Format 'yyyy-MM-dd HH:mm:ss'))
    $samples++

    # HTTP health + overview activity.
    $healthOk = 0; $tokens = -1; $requests = -1; $changed = ''
    try {
        $h = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $Port) -TimeoutSec 5
        if ($h.status) { $healthOk = 1 }
        $o = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/overview" -f $Port) -TimeoutSec 5
        $tokens = [int64]$o.today.total_tokens
        $requests = [int64]$o.today.request_count
        if ($prevTokens -ge 0 -and $tokens -ne $prevTokens) { $changed = 1; $changedCount++ }
        $prevTokens = $tokens
    } catch { $errors++ }
    $row.Add([string]$healthOk); $row.Add([string]$tokens); $row.Add([string]$requests); $row.Add($changed)

    # SSE liveness: ESTABLISHED on the port + hub client count.
    $est = -1; $sseClients = -1
    try {
        $est = @(Get-NetTCPConnection -LocalPort $Port -State Established -ErrorAction Stop).Count
    } catch { }
    try {
        $d = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/debug/stats" -f $Port) -TimeoutSec 5
        $sseClients = [int]$d.sse_clients
    } catch { }
    $row.Add([string]$est); $row.Add([string]$sseClients)

    # Runtime counters + process/WebView2 resources.
    $gor = -1; $heap = -1
    try {
        $r = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/debug/runtime" -f $Port) -TimeoutSec 5
        $gor = [int]$r.goroutines; $heap = [int64]$r.heap_alloc_bytes
    } catch { }
    $handles = -1; $threads = -1; $priv = -1; $wsMB = -1
    $p = Get-Process -Id $proc.Id -ErrorAction SilentlyContinue
    if ($p) {
        $handles = [int]$p.HandleCount; $threads = [int]$p.Threads.Count
        $priv = [int64]$p.PrivateMemorySize64; $wsMB = [int64]$p.WorkingSet64
    }
    $wv = Get-WebView2Memory $proc.Id
    $row.Add([string]$gor); $row.Add([string]$heap); $row.Add([string]$handles)
    $row.Add([string]$threads); $row.Add([string]$priv); $row.Add([string]$wsMB); $row.Add([string]$wv)

    $line = $row -join ','
    if ($OutFile -ne '') { $line | Out-File $OutFile -Append -Encoding ascii }
    Write-Host $line
}

# --- summary ------------------------------------------------------------------
Write-Host ("DONE: samples={0} http_errors={1} today_changed_samples={2}" -f $samples, $errors, $changedCount)
if ($OutFile -ne '') { Write-Host "CSV: $OutFile" }
Write-Host ("Stopping launched instance PID {0}" -f $proc.Id)
Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue