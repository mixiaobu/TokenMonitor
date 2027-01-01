# v105r2-stability.ps1 - v1.0.5 R2 stability runner (Agent E, contract S3).
#
# Scenarios (run one, or -Scenario all for the attach set; background runs
# detached on its own):
#   hide300    300x hide/show via POST /api/v1/debug/window + state verify
#   routes500  500x SPA nav clicks (Playwright, scripts/v105r2-routes.mjs)
#   settings   repeated settings read/write rounds (PUT+GET verify)
#   sse20      20x SSE disconnect/recovery: 10 client-RST + 10 relisten-induced
#   clients3   3 concurrent independent browser processes (v105r2-clients.mjs)
#   window50   50x launch/minimize/restore/hide-to-tray/WM-close/exit cycles
#              (real process exit via tray-window WM_QUERYENDSESSION + relaunch)
#   background >=2h detached sampling run (launches its own instance + SSE holder)
#   report     aggregate existing artifacts into stability-report.md
#
# Every scenario records before/after: alive, private/working set, handles,
# threads, goroutines+heap (/api/v1/debug/runtime), WebView2 subtree, and
# instance log error-line deltas. Outputs land in shots/v105r2-stability/.
#
# Usage (repo root, PS 5.1):
#   powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v105r2-stability.ps1 -Scenario all
#   powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v105r2-stability.ps1 -Scenario background -BackgroundMinutes 125
# ASCII only. Exit 0 = scenario(s) passed.
param(
    [string]$Scenario = "all",
    [int]$Port = 9198,
    [string]$Instance = "v105r2",
    [string]$Exe = "",
    [string]$OutDir = "",
    [int]$HideCycles = 300,
    [int]$SleepMs = 200,           # ms between hide/show steps (200 = fast; show blocks ~250ms)
    [int]$RouteSwitches = 500,
    [int]$SettingsRounds = 100,
    [int]$SseRounds = 20,
    [int]$RstRounds = 10,
    [int]$WindowRounds = 50,
    [int]$WindowPort = 9200,
    [int]$ClientCount = 3,
    [int]$ClientSeconds = 60,
    [int]$BackgroundMinutes = 125,
    [int]$BackgroundIntervalSec = 30,
    [int]$BackgroundPort = 9199,
    [string]$BackgroundInstance = "v105r2bg"
)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }
if ($Exe -eq "") { $Exe = Join-Path $repo "tmp\v105r2\TokenMonitor.exe" }
if (-not [System.IO.Path]::IsPathRooted($Exe)) { $Exe = Join-Path $repo $Exe }
if ($OutDir -eq "") { $OutDir = Join-Path $repo "shots\v105r2-stability" }
if (-not [System.IO.Path]::IsPathRooted($OutDir)) { $OutDir = Join-Path $repo $OutDir }
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Force -Path $OutDir | Out-Null }

$script:RunStart = Get-Date
function Log([string]$m) { Write-Host ("[{0:HH:mm:ss}] {1}" -f (Get-Date), $m) }
$script:StepLog = ""
function Step([string]$m) {
    # unbuffered step trace (survives pipe buffering; written immediately)
    $line = "[{0:HH:mm:ss}] {1}" -f (Get-Date), $m
    Add-Content -Path (Join-Path $OutDir "stability-steps.log") -Value $line -Encoding ascii
    Write-Host $line
}

# ---------------------------------------------------------------------------
# Win32 helpers (message injection only - no cursor/keyboard in this sandbox)
# ---------------------------------------------------------------------------
Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public class TMStab32 {
  [DllImport("user32.dll")] public static extern bool ShowWindow(IntPtr hWnd, int nCmdShow);
  [DllImport("user32.dll")] public static extern bool IsIconic(IntPtr hWnd);
  [DllImport("user32.dll")] public static extern bool IsWindow(IntPtr hWnd);
  [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr hWnd);
  [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr hWnd, uint msg, IntPtr wParam, IntPtr lParam);
  [DllImport("user32.dll")] public static extern IntPtr SendMessage(IntPtr hWnd, uint msg, IntPtr wParam, IntPtr lParam);
  [DllImport("user32.dll")] public static extern int GetClassName(IntPtr hWnd, System.Text.StringBuilder buf, int max);
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint pid);
  [DllImport("user32.dll")] public static extern bool EnumWindows(EnumWindowsProc cb, IntPtr lParam);
  public delegate bool EnumWindowsProc(IntPtr hWnd, IntPtr lParam);
}
"@

function Find-WindowByClass([string]$className, [int]$expectPid) {
    $found = [IntPtr]::Zero
    $cb = [TMStab32+EnumWindowsProc]{
        param($hWnd, $lParam)
        $sb = New-Object System.Text.StringBuilder 256
        [void][TMStab32]::GetClassName($hWnd, $sb, 256)
        if ($sb.ToString() -eq $className) {
            $pid2 = 0
            [void][TMStab32]::GetWindowThreadProcessId($hWnd, [ref]$pid2)
            if ($pid2 -eq $expectPid) { $script:FoundHwnd = $hWnd; return $false }
        }
        return $true
    }
    $script:FoundHwnd = [IntPtr]::Zero
    [void][TMStab32]::EnumWindows($cb, [IntPtr]::Zero)
    return $script:FoundHwnd
}

function Get-MainWindowHandle([int]$procId) {
    $p = Get-Process -Id $procId -ErrorAction SilentlyContinue
    if ($p -and $p.MainWindowHandle -ne [IntPtr]::Zero) { return $p.MainWindowHandle }
    # fallback: first VISIBLE top-level window of the process (the tray window
    # is never shown, so it is excluded by the visibility check).
    $found = [IntPtr]::Zero
    $cb = [TMStab32+EnumWindowsProc]{
        param($hWnd, $lParam)
        $pid2 = 0
        [void][TMStab32]::GetWindowThreadProcessId($hWnd, [ref]$pid2)
        if ($pid2 -eq $procId -and [TMStab32]::IsWindow($hWnd) -and [TMStab32]::IsWindowVisible($hWnd)) {
            $script:FoundHwnd2 = $hWnd
            return $false
        }
        return $true
    }
    $script:FoundHwnd2 = [IntPtr]::Zero
    [void][TMStab32]::EnumWindows($cb, [IntPtr]::Zero)
    return $script:FoundHwnd2
}

# ---------------------------------------------------------------------------
# Metrics (same shapes as v104-cycle.ps1, plus error-log counting)
# ---------------------------------------------------------------------------
function Resolve-TokenMonitorPid([int]$port) {
    $conn = Get-NetTCPConnection -LocalPort $port -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($conn) { return [int]$conn.OwningProcess }
    $procs = Get-Process -Name TokenMonitor -ErrorAction SilentlyContinue
    if ($procs) { return [int]$procs[0].Id }
    return 0
}

function Get-WebView2Tree([int]$rootPid) {
    $all = Get-CimInstance Win32_Process -Filter "Name='msedgewebview2.exe'" -ErrorAction SilentlyContinue
    if (-not $all) { return @{ count = 0; working_set = 0; private_bytes = 0; handles = 0; threads = 0 } }
    $byId = @{}; foreach ($p in $all) { $byId[[int]$p.ProcessId] = $p }
    $parentOf = @{}; foreach ($p in $all) { $parentOf[[int]$p.ProcessId] = [int]$p.ParentProcessId }
    $tmParents = @{}
    foreach ($p in (Get-CimInstance Win32_Process -Filter "Name='TokenMonitor.exe'" -ErrorAction SilentlyContinue)) {
        $tmParents[[int]$p.ProcessId] = [int]$p.ParentProcessId
    }
    $descendants = @()
    foreach ($wid in $byId.Keys) {
        $cur = $wid; $hop = 0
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
        $ws += [int64]$d.WorkingSetSize; $pb += [int64]$d.PrivatePageCount
        $hd += [int]$d.HandleCount; $th += [int]$d.ThreadCount
    }
    return @{ count = $descendants.Count; working_set = $ws; private_bytes = $pb; handles = $hd; threads = $th }
}

function Get-FullSnapshot([int]$procId, [int]$port) {
    $p = Get-Process -Id $procId -ErrorAction SilentlyContinue
    $dbg = $null
    try {
        $r = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/debug/runtime" -f $port) -TimeoutSec 5
        $dbg = @{ goroutines = [int]$r.goroutines; heap_bytes = [int64]$r.heap_alloc_bytes; num_gc = [int]$r.num_gc }
    } catch { $dbg = @{ goroutines = -1; heap_bytes = -1; num_gc = -1 } }
    $wv = Get-WebView2Tree $procId
    return [pscustomobject]@{
        alive           = [bool]$p
        cpu_total_s     = if ($p) { [math]::Round($p.TotalProcessorTime.TotalSeconds, 3) } else { -1 }
        private_bytes   = if ($p) { [int64]$p.PrivateMemorySize64 } else { -1 }
        working_set     = if ($p) { [int64]$p.WorkingSet64 } else { -1 }
        handles         = if ($p) { [int]$p.HandleCount } else { -1 }
        threads         = if ($p) { [int]$p.Threads.Count } else { -1 }
        goroutines      = $dbg.goroutines
        heap_bytes      = $dbg.heap_bytes
        num_gc          = $dbg.num_gc
        wv_count        = $wv.count
        wv_working_set  = $wv.working_set
        wv_private_bytes = $wv.private_bytes
        wv_handles      = $wv.handles
        wv_threads      = $wv.threads
        ts              = (Get-Date).ToString("s")
    }
}

function Get-ErrLogStats([string]$base) {
    # $base = log file without extension; counts lines in .log and .log.err
    $stats = @{ log_lines = 0; err_lines = 0; err_hits = 0; last_hits = @() }
    foreach ($f in @(($base + ".log"), ($base + ".log.err"))) {
        if (Test-Path $f) {
            $lines = @(Get-Content $f -ErrorAction SilentlyContinue)
            $hits = @($lines | Where-Object { $_ -match 'panic|FATAL|fatal|ERROR|WebView2 Error|goroutine \d+ \[' })
            if ($f -like "*.err") { $stats.err_lines = $lines.Count; $stats.err_hits = $hits.Count; $stats.last_hits = @($hits | Select-Object -Last 5) }
            else { $stats.log_lines = $lines.Count }
        }
    }
    return $stats
}

function Invoke-WindowAction([int]$port, [string]$action) {
    try {
        $r = Invoke-RestMethod -Method Post -Uri ("http://127.0.0.1:{0}/api/v1/debug/window" -f $port) `
            -ContentType "application/json" -Body ('{"action":"' + $action + '"}') -TimeoutSec 6
        return [bool]$r.ok
    } catch { return $false }
}

function Get-WindowState([int]$port) {
    try {
        $r = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/debug/window" -f $port) -TimeoutSec 5
        return [string]$r.state
    } catch { return "" }
}

function Write-JsonFile([string]$path, $obj) {
    $dir = Split-Path -Parent $path
    if ($dir -and -not (Test-Path $dir)) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
    ($obj | ConvertTo-Json -Depth 8) | Out-File $path -Encoding utf8
}

function Merge-ProcMetrics($before, $after) {
    $d = [ordered]@{}
    foreach ($k in @("cpu_total_s","private_bytes","working_set","handles","threads","goroutines","heap_bytes","wv_count","wv_working_set","wv_handles","wv_threads")) {
        $b = $before.$k; $a = $after.$k
        $d[$k] = [ordered]@{ before = $b; after = $a; delta = ([double]$a - [double]$b) }
    }
    return $d
}

# ---------------------------------------------------------------------------
# Instance helpers
# ---------------------------------------------------------------------------
function Ensure-AttachInstance {
    $health = $null
    try { $health = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $Port) -TimeoutSec 3 } catch { }
    if ($health -and $health.status) {
        Log ("attach instance already healthy on {0} (pid {1})" -f $Port, (Resolve-TokenMonitorPid $Port))
        return $true
    }
    Log ("starting attach instance: port {0} instance {1} exe {2}" -f $Port, $Instance, $Exe)
    # PS 5.1 trap: Start-Process -Wait can hang when the child's descendants
    # (the app / its WebView2 subtree) inherit the console handle. Launch
    # detached, then wait on the process handle explicitly.
    # Stale-instance cleanup: a previous scenario may have left the app alive
    # on a DIFFERENT port (e.g. an SSE relisten switch-back failure). Kill the
    # pidfile instance first so the fresh launch cannot collide (same
    # TM_INSTANCE kernel object + same appdata DB).
    $pidFile = Join-Path $repo ("tmp\v105-" + $Instance + "-appdata\instance.pid")
    if (Test-Path $pidFile) {
        $stalePid = 0
        if ([int]::TryParse((Get-Content $pidFile -Raw).Trim(), [ref]$stalePid) -and $stalePid -gt 0) {
            $stale = Get-Process -Id $stalePid -ErrorAction SilentlyContinue
            if ($stale) {
                Log ("killing stale instance pid={0} (not on port {1}) before relaunch" -f $stalePid, $Port)
                Stop-Process -Id $stalePid -Force -ErrorAction SilentlyContinue
                Start-Sleep -Milliseconds 800
            }
        }
    }
    $args2 = @("-NoProfile","-ExecutionPolicy","Bypass","-File","scripts\v105-instance.ps1","-Action","Start","-Port","$Port","-Instance",$Instance,"-Exe",$Exe,"-Force")
    $p = Start-Process powershell.exe -ArgumentList $args2 -PassThru -WindowStyle Hidden
    if (-not $p.WaitForExit(120000)) {
        Log "ERROR: v105-instance.ps1 did not exit within 120s"
        try { $p.Kill() } catch { }
        return $false
    }
    $p.Refresh()
    return ($p.ExitCode -eq 0)
}

# ---------------------------------------------------------------------------
# Scenario: hide/show cycles
# ---------------------------------------------------------------------------
function Run-Hide {
    Log "=== scenario hide$HideCycles ==="
    if (-not (Ensure-AttachInstance)) { Log "ERROR: attach instance not healthy"; return $false }
    $procId = Resolve-TokenMonitorPid $Port
    $appdata = Join-Path $repo ("tmp\" + $Instance + "-appdata")
    $errBefore = Get-ErrLogStats (Join-Path $appdata "instance")
    $before = Get-FullSnapshot $procId $Port
    $failHide = 0; $failShow = 0; $stateMismatch = 0
    $samples = @()
    $sw = [Diagnostics.Stopwatch]::StartNew()
    for ($i = 1; $i -le $HideCycles; $i++) {
        if (-not (Invoke-WindowAction $Port "hide")) { $failHide++ }
        Start-Sleep -Milliseconds $SleepMs
        $stHide = Get-WindowState $Port
        if ($stHide -ne "hidden") { $stateMismatch++ }
        if (-not (Invoke-WindowAction $Port "show")) { $failShow++ }
        Start-Sleep -Milliseconds $SleepMs
        $stShow = Get-WindowState $Port
        if ($stShow -ne "visible") { $stateMismatch++ }
        if ($i % 25 -eq 0) {
            $snap = Get-FullSnapshot $procId $Port
            $samples += [pscustomobject]@{ cycle = $i; goroutines = $snap.goroutines; heap_bytes = $snap.heap_bytes; handles = $snap.handles; threads = $snap.threads; wv_count = $snap.wv_count }
            Log ("  hide cycle {0}/{1} done ({2:N0}s)" -f $i, $HideCycles, $sw.Elapsed.TotalSeconds)
        }
    }
    $sw.Stop()
    $after = Get-FullSnapshot $procId $Port
    $errAfter = Get-ErrLogStats (Join-Path $appdata "instance")
    $pass = ($failHide -eq 0 -and $failShow -eq 0 -and $stateMismatch -eq 0)
    $result = [ordered]@{
        scenario = "hide"; cycles = $HideCycles; sleepMs = $SleepMs
        failHide = $failHide; failShow = $failShow; stateMismatch = $stateMismatch
        elapsedSec = [math]::Round($sw.Elapsed.TotalSeconds, 1)
        procMetrics = Merge-ProcMetrics $before $after
        errLog = [ordered]@{ before = $errBefore.err_lines + $errBefore.log_lines; after = $errAfter.err_lines + $errAfter.log_lines; newErrHits = ($errAfter.err_hits - $errBefore.err_hits) }
        samples = $samples
        pass = $pass
        ts = (Get-Date).ToString("s")
    }
    Write-JsonFile (Join-Path $OutDir "stability-hide.json") $result
    $csv = @("cycle,goroutines,heap_bytes,handles,threads,wv_count")
    foreach ($s in $samples) { $csv += ("{0},{1},{2},{3},{4},{5}" -f $s.cycle, $s.goroutines, $s.heap_bytes, $s.handles, $s.threads, $s.wv_count) }
    $csv | Out-File (Join-Path $OutDir "stability-hide.csv") -Encoding ascii
    Log ("hide result: failHide={0} failShow={1} stateMismatch={2} goroutines {3}->{4} handles {5}->{6} => {7}" -f `
        $failHide, $failShow, $stateMismatch, $before.goroutines, $after.goroutines, $before.handles, $after.handles, $(if ($pass) { "PASS" } else { "FAIL" }))
    return $pass
}

# ---------------------------------------------------------------------------
# Scenario: route switches (Playwright)
# ---------------------------------------------------------------------------
function Run-Routes {
    Step "routes: begin (switches=$RouteSwitches)"
    if (-not (Ensure-AttachInstance)) { Step "routes: FAIL attach instance"; return $false }
    Step "routes: instance ok; pid=$(Resolve-TokenMonitorPid $Port)"
    $procId = Resolve-TokenMonitorPid $Port
    $appdata = Join-Path $repo ("tmp\" + $Instance + "-appdata")
    $errBefore = Get-ErrLogStats (Join-Path $appdata "instance")
    Step "routes: err stats done"
    $before = Get-FullSnapshot $procId $Port
    Step "routes: before snapshot done (goroutines=$($before.goroutines))"
    $jsonPath = Join-Path $OutDir "stability-routes.json"
    $args2 = @("scripts\v105r2-routes.mjs","--base-url","http://127.0.0.1:$Port","--switches","$RouteSwitches","--sample-every","25","--out",$jsonPath)
    Step "routes: launching node: node $($args2 -join ' ')"
    $p = Start-Process node -ArgumentList $args2 -PassThru -WindowStyle Hidden -RedirectStandardOutput (Join-Path $OutDir "stability-routes.log") -RedirectStandardError (Join-Path $OutDir "stability-routes.log.err")
    if (-not $p.WaitForExit(600000)) { Step "routes: node TIMEOUT after 600s"; try { $p.Kill() } catch { } }
    $p.Refresh()
    # PS 5.1 trap: with -RedirectStandard* on Start-Process, $p.ExitCode stays
    # empty after exit -> gate on the node-written JSON instead (exit code is
    # informational only).
    Step "routes: node exited code=$($p.ExitCode)"
    $after = Get-FullSnapshot $procId $Port
    $errAfter = Get-ErrLogStats (Join-Path $appdata "instance")
    $node = $null
    if (Test-Path $jsonPath) { $node = Get-Content $jsonPath -Raw -Encoding UTF8 | ConvertFrom-Json }
    $pass = ($node -and $node.pass)
    $result = [ordered]@{
        scenario = "routes"; switches = $RouteSwitches; nodeExit = $p.ExitCode
        node = $node
        procMetrics = Merge-ProcMetrics $before $after
        errLog = [ordered]@{ before = $errBefore.err_lines + $errBefore.log_lines; after = $errAfter.err_lines + $errAfter.log_lines; newErrHits = ($errAfter.err_hits - $errBefore.err_hits); lastHits = $errAfter.last_hits }
        pass = $pass
        ts = (Get-Date).ToString("s")
    }
    Write-JsonFile (Join-Path $OutDir "stability-routes-full.json") $result
    Log ("routes result: exit={0} failures={1} pageErrors={2} goroutines {3}->{4} => {5}" -f `
        $p.ExitCode, $(if ($node) { $node.failures } else { "?" }), $(if ($node) { $node.pageErrors.Count } else { "?" }), $before.goroutines, $after.goroutines, $(if ($pass) { "PASS" } else { "FAIL" }))
    return $pass
}

# ---------------------------------------------------------------------------
# Scenario: settings repeated read/write
# ---------------------------------------------------------------------------
function Run-Settings {
    Log "=== scenario settings ($SettingsRounds rounds) ==="
    if (-not (Ensure-AttachInstance)) { return $false }
    $procId = Resolve-TokenMonitorPid $Port
    $appdata = Join-Path $repo ("tmp\" + $Instance + "-appdata")
    # capture originals for restore
    $orig = $null
    try { $orig = (Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/settings" -f $Port) -TimeoutSec 5).settings } catch { }
    $origTheme = if ($orig -and $orig.appearance) { $orig.appearance.theme } else { "light" }
    $origInterval = if ($orig -and $orig.collection) { $orig.collection.engine_interval_ms } else { 1000 }
    $errBefore = Get-ErrLogStats (Join-Path $appdata "instance")
    $before = Get-FullSnapshot $procId $Port
    $failPut = 0; $failGet = 0
    $sw = [Diagnostics.Stopwatch]::StartNew()
    for ($i = 1; $i -le $SettingsRounds; $i++) {
        $theme = if ($i % 2 -eq 0) { "dark" } else { "light" }
        $interval = if ($i % 2 -eq 0) { 2000 } else { 1000 }
        try {
            $r1 = Invoke-RestMethod -Method Put -Uri ("http://127.0.0.1:{0}/api/v1/settings" -f $Port) -ContentType "application/json" -Body ('{"appearance":{"theme":"' + $theme + '"}}') -TimeoutSec 6
        } catch { $failPut++; $r1 = $null }
        try {
            $r2 = Invoke-RestMethod -Method Put -Uri ("http://127.0.0.1:{0}/api/v1/settings" -f $Port) -ContentType "application/json" -Body ('{"collection":{"engine_interval_ms":' + $interval + '}}') -TimeoutSec 6
        } catch { $failPut++; $r2 = $null }
        try {
            $g = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/settings" -f $Port) -TimeoutSec 6
            if (-not $g.settings -or $g.settings.appearance.theme -ne $theme -or $g.settings.collection.engine_interval_ms -ne $interval) { $failGet++ }
        } catch { $failGet++ }
        if ($i % 25 -eq 0) { Log ("  settings round {0}/{1} ({2:N0}s)" -f $i, $SettingsRounds, $sw.Elapsed.TotalSeconds) }
    }
    $sw.Stop()
    # restore originals
    try {
        Invoke-RestMethod -Method Put -Uri ("http://127.0.0.1:{0}/api/v1/settings" -f $Port) -ContentType "application/json" -Body ('{"appearance":{"theme":"' + $origTheme + '"},"collection":{"engine_interval_ms":' + $origInterval + '}}') -TimeoutSec 6 | Out-Null
    } catch { }
    $after = Get-FullSnapshot $procId $Port
    $errAfter = Get-ErrLogStats (Join-Path $appdata "instance")
    $pass = ($failPut -eq 0 -and $failGet -eq 0)
    $result = [ordered]@{
        scenario = "settings"; rounds = $SettingsRounds
        failPut = $failPut; failGet = $failGet
        elapsedSec = [math]::Round($sw.Elapsed.TotalSeconds, 1)
        procMetrics = Merge-ProcMetrics $before $after
        errLog = [ordered]@{ before = $errBefore.err_lines + $errBefore.log_lines; after = $errAfter.err_lines + $errAfter.log_lines; newErrHits = ($errAfter.err_hits - $errBefore.err_hits) }
        pass = $pass
        ts = (Get-Date).ToString("s")
    }
    Write-JsonFile (Join-Path $OutDir "stability-settings.json") $result
    Log ("settings result: failPut={0} failGet={1} goroutines {2}->{3} => {4}" -f $failPut, $failGet, $before.goroutines, $after.goroutines, $(if ($pass) { "PASS" } else { "FAIL" }))
    return $pass
}

# ---------------------------------------------------------------------------
# Scenario: SSE disconnect/recovery
# ---------------------------------------------------------------------------
function Run-Sse {
    Log "=== scenario sse$SseRounds ==="
    if (-not (Ensure-AttachInstance)) { return $false }
    $procId = Resolve-TokenMonitorPid $Port
    $appdata = Join-Path $repo ("tmp\" + $Instance + "-appdata")
    $errBefore = Get-ErrLogStats (Join-Path $appdata "instance")
    $before = Get-FullSnapshot $procId $Port
    $jsonPath = Join-Path $OutDir "stability-sse.json"
    $args2 = @("scripts\v105r2-sse.mjs","--base-url","http://127.0.0.1:$Port","--rounds","$SseRounds","--rst-rounds","$RstRounds","--out",$jsonPath)
    $p = Start-Process node -ArgumentList $args2 -PassThru -WindowStyle Hidden -RedirectStandardOutput (Join-Path $OutDir "stability-sse.log") -RedirectStandardError (Join-Path $OutDir "stability-sse.log.err")
    if (-not $p.WaitForExit(600000)) { Log "sse: node TIMEOUT after 600s"; try { $p.Kill() } catch { } }
    $p.Refresh()
    $after = Get-FullSnapshot $procId $Port
    $errAfter = Get-ErrLogStats (Join-Path $appdata "instance")
    $node = $null
    if (Test-Path $jsonPath) { $node = Get-Content $jsonPath -Raw -Encoding UTF8 | ConvertFrom-Json }
    # gate: node must have completed ALL rounds (a mid-run death leaves a
    # partial JSON - the round count catches it; a stale JSON from an earlier
    # smaller run also fails this check).
    $pass = ($node -and $node.pass -and (@($node.rounds).Count -ge $SseRounds))
    $result = [ordered]@{
        scenario = "sse"; rounds = $SseRounds; rstRounds = $RstRounds; nodeExit = $p.ExitCode
        nodeRoundsCompleted = $(if ($node) { @($node.rounds).Count } else { 0 })
        node = $node
        procMetrics = Merge-ProcMetrics $before $after
        errLog = [ordered]@{ before = $errBefore.err_lines + $errBefore.log_lines; after = $errAfter.err_lines + $errAfter.log_lines; newErrHits = ($errAfter.err_hits - $errBefore.err_hits); lastHits = $errAfter.last_hits }
        pass = $pass
        ts = (Get-Date).ToString("s")
    }
    Write-JsonFile (Join-Path $OutDir "stability-sse-full.json") $result
    $roundFails = if ($node) { @($node.rounds | Where-Object { -not $_.ok }).Count } else { "?" }
    Log ("sse result: exit={0} roundFails={1} goroutines {2}->{3} => {4}" -f $p.ExitCode, $roundFails, $before.goroutines, $after.goroutines, $(if ($pass) { "PASS" } else { "FAIL" }))
    return $pass
}

# ---------------------------------------------------------------------------
# Scenario: multi-client concurrency
# ---------------------------------------------------------------------------
function Run-Clients {
    Log "=== scenario clients$ClientCount ==="
    if (-not (Ensure-AttachInstance)) { return $false }
    $procId = Resolve-TokenMonitorPid $Port
    $appdata = Join-Path $repo ("tmp\" + $Instance + "-appdata")
    $errBefore = Get-ErrLogStats (Join-Path $appdata "instance")
    $before = Get-FullSnapshot $procId $Port
    $jsonPath = Join-Path $OutDir "stability-clients.json"
    $args2 = @("scripts\v105r2-clients.mjs","--base-url","http://127.0.0.1:$Port","--clients","$ClientCount","--seconds","$ClientSeconds","--out",$jsonPath)
    $p = Start-Process node -ArgumentList $args2 -PassThru -WindowStyle Hidden -RedirectStandardOutput (Join-Path $OutDir "stability-clients.log") -RedirectStandardError (Join-Path $OutDir "stability-clients.log.err")
    if (-not $p.WaitForExit(900000)) { Log "clients: node TIMEOUT after 900s"; try { $p.Kill() } catch { } }
    $p.Refresh()
    $after = Get-FullSnapshot $procId $Port
    $errAfter = Get-ErrLogStats (Join-Path $appdata "instance")
    $node = $null
    if (Test-Path $jsonPath) { $node = Get-Content $jsonPath -Raw -Encoding UTF8 | ConvertFrom-Json }
    $pass = ($node -and $node.pass)
    $result = [ordered]@{
        scenario = "clients"; count = $ClientCount; seconds = $ClientSeconds; nodeExit = $p.ExitCode
        node = $node
        procMetrics = Merge-ProcMetrics $before $after
        errLog = [ordered]@{ before = $errBefore.err_lines + $errBefore.log_lines; after = $errAfter.err_lines + $errAfter.log_lines; newErrHits = ($errAfter.err_hits - $errBefore.err_hits); lastHits = $errAfter.last_hits }
        pass = $pass
        ts = (Get-Date).ToString("s")
    }
    Write-JsonFile (Join-Path $OutDir "stability-clients-full.json") $result
    Log ("clients result: exit={0} goroutineDelta={1} => {2}" -f $p.ExitCode, $(if ($node) { $node.goroutineDelta } else { "?" }), $(if ($pass) { "PASS" } else { "FAIL" }))
    return $pass
}

# ---------------------------------------------------------------------------
# Scenario: window lifecycle (minimize/tray/restore/exit) x N with relaunch
# ---------------------------------------------------------------------------
function Run-Window {
    Log "=== scenario window$WindowRounds ==="
    if (-not (Test-Path $Exe)) { Log "ERROR: exe not found $Exe"; return $false }
    $wAppdata = Join-Path $repo ("tmp\" + $Instance + "-window-appdata")
    if (-not (Test-Path $wAppdata)) { New-Item -ItemType Directory -Force -Path $wAppdata | Out-Null }
    # config (no BOM): port WindowPort, engine 9091, start_minimized, close_to_tray
    $cfgDir = Join-Path $wAppdata "TokenMonitor"
    if (-not (Test-Path $cfgDir)) { New-Item -ItemType Directory -Force -Path $cfgDir | Out-Null }
    $cfgPath = Join-Path $cfgDir "config.json"
    if (-not (Test-Path $cfgPath)) {
        $cfg = [ordered]@{
            demo_mode = $false
            engine = [ordered]@{ type = "basalt"; base_url = "http://127.0.0.1:9091" }
            collection = [ordered]@{ engine_interval_ms = 1000; hardware_interval_ms = 2000; slots_interval_ms = 1000; request_retention_days = 30; history_retention_days = 366 }
            network = [ordered]@{ lan_enabled = $false; port = $WindowPort; bind_address = "127.0.0.1" }
            appearance = [ordered]@{ theme = "light" }
            desktop = [ordered]@{ close_to_tray = $true; start_minimized = $true }
        }
        [System.IO.File]::WriteAllText($cfgPath, ($cfg | ConvertTo-Json -Depth 6), (New-Object System.Text.UTF8Encoding($false)))
    }
    # refuse to collide
    if (Get-NetTCPConnection -LocalPort $WindowPort -State Listen -ErrorAction SilentlyContinue) {
        Log "ERROR: WindowPort $WindowPort already has a listener"; return $false
    }
    $env:TM_INSTANCE = $Instance + "-win"
    $env:APPDATA = $wAppdata
    $exitFile = Join-Path $wAppdata "exit-code.txt"
    if (Test-Path $exitFile) { Remove-Item $exitFile -Force }
    $env:TM_EXIT_FILE = $exitFile

    $rows = @()
    $allOk = $true
    $sw = [Diagnostics.Stopwatch]::StartNew()
    for ($round = 1; $round -le $WindowRounds; $round++) {
        $r = [ordered]@{ round = $round }
        Step "window round $round/${WindowRounds}: begin"
        # 1. launch via a cmd.exe wrapper: PS 5.1 Start-Process with
        #    -RedirectStandard* leaves $p.ExitCode EMPTY after exit (verified),
        #    so the wrapper's own (unredirected) process gives a reliable exit
        #    code while cmd does the stdout/stderr redirection. Paths here have
        #    no spaces (repo layout), so no quoting needed.
        $logOut = Join-Path $wAppdata ("win-round-{0}.out" -f $round)
        $logErr = Join-Path $wAppdata ("win-round-{0}.err" -f $round)
        # safety: the port must be free before launch (a stuck previous round
        # would otherwise make the new instance pop the port-in-use MessageBox)
        $prevLis = Get-NetTCPConnection -LocalPort $WindowPort -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
        if ($prevLis) {
            Step "window round ${round}: port $WindowPort still held by pid $($prevLis.OwningProcess) - killing"
            Stop-Process -Id ([int]$prevLis.OwningProcess) -Force -ErrorAction SilentlyContinue
            Start-Sleep -Milliseconds 800
        }
        $cmdArgs = "/c " + $Exe + " > " + $logOut + " 2> " + $logErr
        $proc = Start-Process cmd.exe -ArgumentList $cmdArgs -WorkingDirectory (Split-Path -Parent $Exe) -PassThru -WindowStyle Hidden
        $healthy = $false
        for ($w = 0; $w -lt 40; $w++) {
            Start-Sleep -Milliseconds 500
            try {
                $h = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $WindowPort) -TimeoutSec 2
                if ($h.status) { $healthy = $true; break }
            } catch { }
        }
        $r.launchHealthy = $healthy
        if (-not $healthy) { $r.error = "health timeout"; $rows += [pscustomobject]$r; $allOk = $false; break }
        # the APP pid = the listener on WindowPort (cmd.exe is the wrapper)
        $procId = Resolve-TokenMonitorPid $WindowPort
        Step "window round ${round}: healthy (wrapper pid=$($proc.Id) app pid=$procId)"
        # 2. pre-exit snapshot (leak comparison baseline per round)
        $snap = Get-FullSnapshot $procId $WindowPort
        $r.handles = $snap.handles; $r.threads = $snap.threads; $r.goroutines = $snap.goroutines
        $r.working_set_mb = [math]::Round($snap.working_set / 1MB, 1); $r.wv_count = $snap.wv_count
        # 3. show (window starts minimized per config)
        $showOk = Invoke-WindowAction $WindowPort "show"
        Start-Sleep -Milliseconds 300
        $r.showOk = $showOk -and ((Get-WindowState $WindowPort) -eq "visible")
        # 4. minimize via message injection
        $hwnd = Get-MainWindowHandle $procId
        $minOk = $false; $restOk = $false
        if ($hwnd -ne [IntPtr]::Zero) {
            [void][TMStab32]::ShowWindow($hwnd, 6)  # SW_MINIMIZE
            Start-Sleep -Milliseconds 300
            $minOk = [TMStab32]::IsIconic($hwnd)
            [void][TMStab32]::ShowWindow($hwnd, 9)  # SW_RESTORE
            Start-Sleep -Milliseconds 300
            $restOk = -not [TMStab32]::IsIconic($hwnd)
        }
        $r.minimizeOk = $minOk; $r.restoreOk = $restOk
        # 5. hide to tray via debug endpoint + state verify
        $hideOk = Invoke-WindowAction $WindowPort "hide"
        Start-Sleep -Milliseconds 250
        $r.hideOk = $hideOk -and ((Get-WindowState $WindowPort) -eq "hidden")
        # 6. show again
        $show2Ok = Invoke-WindowAction $WindowPort "show"
        Start-Sleep -Milliseconds 250
        $r.show2Ok = $show2Ok -and ((Get-WindowState $WindowPort) -eq "visible")
        # 7. every 5th round: WM_CLOSE -> close_to_tray -> hidden (extra path)
        if ($round % 5 -eq 0) {
            $closeOk = $false
            if ($hwnd -ne [IntPtr]::Zero -and [TMStab32]::IsWindow($hwnd)) {
                [void][TMStab32]::PostMessage($hwnd, 0x0010, [IntPtr]::Zero, [IntPtr]::Zero)  # WM_CLOSE
                Start-Sleep -Milliseconds 600
                $closeOk = (Get-WindowState $WindowPort) -eq "hidden"
                [void][TMStab32]::PostMessage($hwnd, 0x0010, [IntPtr]::Zero, [IntPtr]::Zero)  # restore for exit round
                Start-Sleep -Milliseconds 300
            }
            $r.closeToTrayOk = $closeOk
        }
        # 8. exit: tray-window WM_QUERYENDSESSION (message injection, no mouse).
        #    Non-blocking wait with HTTP-health sampling: a blocking SendMessage
        #    would freeze the SCRIPT thread inside wndProc (round-2 lesson), so
        #    poll aliveness every 2s for 30s instead; then kill + record.
        $trayHwnd = Find-WindowByClass "TokenMonitorTrayWindow" $procId
        $exitMethod = ""
        $posted = $false
        if ($trayHwnd -ne [IntPtr]::Zero) {
            $posted = [TMStab32]::PostMessage($trayHwnd, 0x0011, [IntPtr]::Zero, [IntPtr]::Zero)  # WM_QUERYENDSESSION
            $exitMethod = "tray-wm-queryendsession"
            Step "window round ${round}: tray hwnd=$trayHwnd postMessage=$posted"
        } else {
            $exitMethod = "kill-fallback"
            Step "window round ${round}: tray window NOT found (pid=$procId) - kill fallback"
        }
        $tExit = [Diagnostics.Stopwatch]::StartNew()
        $exited = $false
        $exitTrace = @()
        $nextTrace = 5
        while ($tExit.Elapsed.TotalSeconds -lt 30) {
            $exited = $proc.WaitForExit(2000)
            if ($exited) { break }
            $sec = [int][math]::Round($tExit.Elapsed.TotalSeconds)
            $alive = $false
            try { $hh = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $WindowPort) -TimeoutSec 2; $alive = [bool]$hh.status } catch { }
            $exitTrace += ("{0}s:alive={1}" -f $sec, $(if ($alive) { 1 } else { 0 }))
            if ($sec -ge $nextTrace) {
                Step "window round ${round}: exit wait ${sec}s (http alive=$alive)"
                $nextTrace += 5
            }
        }
        if (-not $exited) {
            $stillLis = Get-NetTCPConnection -LocalPort $WindowPort -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
            Step "window round ${round}: did NOT exit in 30s (portHeld=$([bool]$stillLis)) trace=[$($exitTrace -join ',')] - killing"
            try { $proc.Kill() } catch { }
            try { Stop-Process -Id $procId -Force -ErrorAction SilentlyContinue } catch { }
            $exited = $proc.WaitForExit(5000)
        }
        $tExit.Stop()
        $r.exitMethod = $exitMethod
        $r.exited = $exited
        $r.exitCode = if ($exited) { $proc.ExitCode } else { -999 }
        $r.exitWaitMs = [math]::Round($tExit.Elapsed.TotalMilliseconds)
        $r.exitFileReason = if (Test-Path $exitFile) { (Get-Content $exitFile -Raw).Trim() } else { "" }
        $r.portClosed = -not [bool](Get-NetTCPConnection -LocalPort $WindowPort -State Listen -ErrorAction SilentlyContinue)
        $r.ok = ($r.launchHealthy -and $r.showOk -and $r.minimizeOk -and $r.restoreOk -and $r.hideOk -and $r.show2Ok -and $exited -and ($r.exitCode -eq 0) -and $r.portClosed -and $(if ($round % 5 -eq 0) { $r.closeToTrayOk } else { $true }))
        if (-not $r.ok) { $allOk = $false }
        $rows += [pscustomobject]$r
        Log ("  window round {0}/{1}: exit={2} method={3} handles={4} goroutines={5} => {6}" -f `
            $round, $WindowRounds, $r.exitCode, $exitMethod, $r.handles, $r.goroutines, $(if ($r.ok) { "OK" } else { "FAIL" }))
        Start-Sleep -Milliseconds 500
    }
    $sw.Stop()
    # leak check: compare round-1 vs last-round pre-exit snapshots (same phase)
    $first = $rows | Select-Object -First 1
    $last = $rows | Select-Object -Last 1
    $leak = [ordered]@{
        handlesDelta = ([int]$last.handles - [int]$first.handles)
        threadsDelta = ([int]$last.threads - [int]$first.threads)
        goroutinesDelta = ([int]$last.goroutines - [int]$first.goroutines)
        wsDeltaMB = [math]::Round(([double]$last.working_set_mb - [double]$first.working_set_mb), 1)
    }
    $csv = @("round,launchHealthy,showOk,minimizeOk,restoreOk,hideOk,show2Ok,closeToTrayOk,exitMethod,exited,exitCode,exitWaitMs,exitFileReason,portClosed,handles,threads,goroutines,working_set_mb,wv_count,ok")
    foreach ($r in $rows) {
        $csv += ("{0},{1},{2},{3},{4},{5},{6},{7},{8},{9},{10},{11},{12},{13},{14},{15},{16},{17},{18},{19}" -f `
            $r.round, $r.launchHealthy, $r.showOk, $r.minimizeOk, $r.restoreOk, $r.hideOk, $r.show2Ok, `
            $(if ($null -ne $r.PSObject.Properties["closeToTrayOk"]) { $r.closeToTrayOk } else { "" }), `
            $r.exitMethod, $r.exited, $r.exitCode, $r.exitWaitMs, ('"' + ($r.exitFileReason -replace '["\r\n]+', " ") + '"'), `
            $r.portClosed, $r.handles, $r.threads, $r.goroutines, $r.working_set_mb, $r.wv_count, $r.ok)
    }
    $csv | Out-File (Join-Path $OutDir "stability-window.csv") -Encoding ascii
    $result = [ordered]@{
        scenario = "window"; rounds = $WindowRounds; completed = $rows.Count
        allOk = $allOk; leak = $leak
        elapsedSec = [math]::Round($sw.Elapsed.TotalSeconds, 1)
        pass = ($allOk -and $rows.Count -eq $WindowRounds)
        ts = (Get-Date).ToString("s")
    }
    Write-JsonFile (Join-Path $OutDir "stability-window.json") $result
    Log ("window result: rounds={0}/{1} leak(handles={2} threads={3} goroutines={4} ws={5}MB) => {6}" -f `
        $rows.Count, $WindowRounds, $leak.handlesDelta, $leak.threadsDelta, $leak.goroutinesDelta, $leak.wsDeltaMB, $(if ($result.pass) { "PASS" } else { "FAIL" }))
    return $result.pass
}

# ---------------------------------------------------------------------------
# Scenario: >=2h background (self-launching; run detached)
# ---------------------------------------------------------------------------
function Run-Background {
    Log "=== scenario background (${BackgroundMinutes}min, port $BackgroundPort) ==="
    if (-not (Test-Path $Exe)) { Log "ERROR: exe not found $Exe"; return $false }
    $bgAppdata = Join-Path $repo ("tmp\" + $BackgroundInstance + "-appdata")
    if (-not (Test-Path $bgAppdata)) { New-Item -ItemType Directory -Force -Path $bgAppdata | Out-Null }
    $cfgDir = Join-Path $bgAppdata "TokenMonitor"
    if (-not (Test-Path $cfgDir)) { New-Item -ItemType Directory -Force -Path $cfgDir | Out-Null }
    $cfgPath = Join-Path $cfgDir "config.json"
    if (-not (Test-Path $cfgPath)) {
        $cfg = [ordered]@{
            demo_mode = $false
            engine = [ordered]@{ type = "basalt"; base_url = "http://127.0.0.1:9091" }
            collection = [ordered]@{ engine_interval_ms = 1000; hardware_interval_ms = 2000; slots_interval_ms = 1000; request_retention_days = 30; history_retention_days = 366 }
            network = [ordered]@{ lan_enabled = $false; port = $BackgroundPort; bind_address = "127.0.0.1" }
            appearance = [ordered]@{ theme = "light" }
            desktop = [ordered]@{ close_to_tray = $true; start_minimized = $true }
        }
        [System.IO.File]::WriteAllText($cfgPath, ($cfg | ConvertTo-Json -Depth 6), (New-Object System.Text.UTF8Encoding($false)))
    }
    if (Get-NetTCPConnection -LocalPort $BackgroundPort -State Listen -ErrorAction SilentlyContinue) {
        Log "ERROR: BackgroundPort $BackgroundPort already has a listener"; return $false
    }
    $env:TM_INSTANCE = $BackgroundInstance
    $env:APPDATA = $bgAppdata
    $env:TOKENMONITOR_DEBUG = "1"
    $instLog = Join-Path $bgAppdata "instance"
    $proc = Start-Process -FilePath $Exe -WorkingDirectory (Split-Path -Parent $Exe) -PassThru `
        -RedirectStandardOutput ($instLog + ".log") -RedirectStandardError ($instLog + ".log.err")
    Log ("launched background instance pid={0} appdata={1} port={2}" -f $proc.Id, $bgAppdata, $BackgroundPort)
    $healthy = $false
    for ($w = 0; $w -lt 60; $w++) {
        Start-Sleep -Milliseconds 500
        try { $h = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $BackgroundPort) -TimeoutSec 3; if ($h.status) { $healthy = $true; break } } catch { }
    }
    if (-not $healthy) { Log "ERROR: background health never came up"; return $false }
    # SSE holder (2 long-lived streams)
    $sseStatus = Join-Path $repo ("tmp\" + $BackgroundInstance + "-sse-status.json")
    $holderArgs = @("scripts\v105r2-sse-holder.mjs","--base-url","http://127.0.0.1:$BackgroundPort","--streams","2","--status-file",$sseStatus,"--duration-min","$($BackgroundMinutes + 5)")
    $holder = Start-Process node -ArgumentList $holderArgs -PassThru -WindowStyle Hidden `
        -RedirectStandardOutput (Join-Path $bgAppdata "sse-holder.out") -RedirectStandardError (Join-Path $bgAppdata "sse-holder.err")
    Log ("sse-holder pid={0}" -f $holder.Id)

    $csvPath = Join-Path $OutDir "stability-background.csv"
    $header = "timestamp,health_ok,version,today_tokens,today_requests,established,sse_clients,goroutines,heap_bytes,num_gc,handles,threads,private_bytes,working_set,wv_count,wv_working_set,err_log_total,err_log_new,http_errors,sse_frames,sse_reconnects,sse_errors"
    $header | Out-File $csvPath -Encoding ascii
    $deadline = (Get-Date).AddMinutes($BackgroundMinutes)
    $prevErrTotal = 0
    $httpErrors = 0
    $sample = 0
    $rows = @()
    while ((Get-Date) -lt $deadline) {
        $row = [ordered]@{ timestamp = (Get-Date).ToString("s") }
        $healthOk = $false; $version = ""; $todayTok = -1; $todayReq = -1
        try {
            $h = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $BackgroundPort) -TimeoutSec 5
            $healthOk = [bool]$h.status; $version = [string]$h.version
        } catch { $httpErrors++ }
        try {
            $ov = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/overview" -f $BackgroundPort) -TimeoutSec 5
            if ($ov.today) { $todayTok = [int64]$ov.today.total_tokens; $todayReq = [int]$ov.today.request_count }
        } catch { $httpErrors++ }
        $est = @(Get-NetTCPConnection -LocalPort $BackgroundPort -State Established -ErrorAction SilentlyContinue).Count
        $sseClients = -1
        try {
            $st = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/debug/stats" -f $BackgroundPort) -TimeoutSec 5
            $sseClients = [int]$st.sse_clients
        } catch { $httpErrors++ }
        $gor = -1; $heap = -1; $ngc = -1
        try {
            $rt = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/debug/runtime" -f $BackgroundPort) -TimeoutSec 5
            $gor = [int]$rt.goroutines; $heap = [int64]$rt.heap_alloc_bytes; $ngc = [int]$rt.num_gc
        } catch { $httpErrors++ }
        $p = Get-Process -Id $proc.Id -ErrorAction SilentlyContinue
        $wv = Get-WebView2Tree ([int]$proc.Id)
        $errStats = Get-ErrLogStats $instLog
        $errTotal = $errStats.err_lines + $errStats.log_lines
        $errNew = $errTotal - $prevErrTotal; $prevErrTotal = $errTotal
        $holderFrames = -1; $holderReconn = -1; $holderErrs = -1
        if (Test-Path $sseStatus) {
            try {
                $hs = Get-Content $sseStatus -Raw | ConvertFrom-Json
                $holderFrames = [int](@($hs.streams | Measure-Object -Property frames -Sum).Sum)
                $holderReconn = [int](@($hs.streams | Measure-Object -Property reconnects -Sum).Sum)
                $holderErrs = [int](@($hs.streams | Measure-Object -Property errors -Sum).Sum)
            } catch { }
        }
        $line = "{0},{1},{2},{3},{4},{5},{6},{7},{8},{9},{10},{11},{12},{13},{14},{15},{16},{17},{18},{19},{20},{21}" -f `
            $row.timestamp, $(if ($healthOk) { 1 } else { 0 }), $version, $todayTok, $todayReq, $est, $sseClients, `
            $gor, $heap, $ngc, $(if ($p) { [int]$p.HandleCount } else { -1 }), $(if ($p) { [int]$p.Threads.Count } else { -1 }), `
            $(if ($p) { [int64]$p.PrivateMemorySize64 } else { -1 }), $(if ($p) { [int64]$p.WorkingSet64 } else { -1 }), `
            $wv.count, $wv.working_set, $errTotal, $errNew, $httpErrors, $holderFrames, $holderReconn, $holderErrs
        $line | Out-File $csvPath -Append -Encoding ascii
        $sample++
        if ($sample % 10 -eq 0) {
            Log ("  bg sample {0} at {1:HH:mm:ss}: health={2} gor={3} handles={4} errNew={5} sseFrames={6} reconnects={7}" -f `
                $sample, (Get-Date), $healthOk, $gor, $(if ($p) { [int]$p.HandleCount } else { -1 }), $errNew, $holderFrames, $holderReconn)
        }
        $rows += [pscustomobject]@{ health = $healthOk; gor = $gor; handles = $(if ($p) { [int]$p.HandleCount } else { -1 }); heap = $heap }
        $sleepSec = $BackgroundIntervalSec
        while ($sleepSec -gt 0 -and (Get-Date) -lt $deadline) { Start-Sleep -Seconds 1; $sleepSec-- }
    }
    # stop holder + instance
    try { $holder.Kill() } catch { }
    try { Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue } catch { }
    Start-Sleep -Seconds 2
    # verdict
    $healthFails = @($rows | Where-Object { -not $_.health }).Count
    $gorVals = @($rows | Where-Object { $_.gor -ge 0 } | Select-Object -Skip 3 | ForEach-Object { $_.gor })
    $gorFlat = $true
    if ($gorVals.Count -ge 2) {
        $gMin = ($gorVals | Measure-Object -Minimum).Minimum
        $gMax = ($gorVals | Measure-Object -Maximum).Maximum
        $gorFlat = ($gMax - $gMin) -le 10
    }
    $handleVals = @($rows | Where-Object { $_.handles -ge 0 } | Select-Object -Skip 3 | ForEach-Object { $_.handles })
    $handlesFlat = $true
    if ($handleVals.Count -ge 2) {
        $hMin = ($handleVals | Measure-Object -Minimum).Minimum
        $hMax = ($handleVals | Measure-Object -Maximum).Maximum
        $handlesFlat = ($hMax - $hMin) -le 40
    }
    $pass = ($healthFails -eq 0 -and $gorFlat -and $handlesFlat)
    $result = [ordered]@{
        scenario = "background"; minutes = $BackgroundMinutes; samples = $sample
        healthFails = $healthFails; goroutinesFlat = $gorFlat; handlesFlat = $handlesFlat
        httpErrors = $httpErrors; pass = $pass
        ts = (Get-Date).ToString("s")
    }
    Write-JsonFile (Join-Path $OutDir "stability-background.json") $result
    Log ("background result: samples={0} healthFails={1} gorFlat={2} handlesFlat={3} httpErrors={4} => {5}" -f `
        $sample, $healthFails, $gorFlat, $handlesFlat, $httpErrors, $(if ($pass) { "PASS" } else { "FAIL" }))
    return $pass
}

# ---------------------------------------------------------------------------
# Scenario: report aggregation
# ---------------------------------------------------------------------------
function Write-Report {
    Log "=== writing stability-report.md ==="
    $lines = @()
    $lines += "# TokenMonitor v1.0.5 R2 stability report (Agent E)"
    $lines += ""
    $lines += ("Generated: {0}  (run start: {1})" -f (Get-Date).ToString("s"), $script:RunStart.ToString("s"))
    $lines += ""
    $lines += "## Environment"
    $lines += ("- exe: {0}" -f $Exe)
    $lines += ("- attach instance: port {0} instance {1}" -f $Port, $Instance)
    $lines += ("- window scenario: port {1}; background: port {2} instance {3}" -f $Port, $WindowPort, $BackgroundPort, $BackgroundInstance)
    $lines += ""
    $files = Get-ChildItem $OutDir -Filter "stability-*.json" -ErrorAction SilentlyContinue
    foreach ($f in $files) {
        try {
            $j = Get-Content $f.FullName -Raw -Encoding UTF8 | ConvertFrom-Json
            $lines += ("## {0}" -f $f.Name)
            $lines += ("- scenario={0} pass={1} ts={2}" -f $j.scenario, $j.pass, $j.ts)
            if ($j.procMetrics) {
                foreach ($k in @("goroutines","handles","threads","working_set","wv_count")) {
                    if ($j.procMetrics.$k) {
                        $m = $j.procMetrics.$k
                        $lines += ("- {0}: {1} -> {2} (delta {3})" -f $k, $m.before, $m.after, $m.delta)
                    }
                }
            }
            if ($j.node) {
                if ($j.node.failures -ne $null) { $lines += ("- node failures: {0}/{1}; pageErrors={2}" -f $j.node.failures, $j.node.switches, $j.node.pageErrors.Count) }
                if ($j.node.rounds) {
                    $rf = @($j.node.rounds | Where-Object { -not $_.ok })
                    $lines += ("- node rounds ok={0} fail={1}" -f ($j.node.rounds.Count - $rf.Count), $rf.Count)
                }
                if ($j.node.perClient) {
                    foreach ($c in $j.node.perClient) {
                        $lines += ("- client {0} ({1}): frames={2} pageErrors={3} 5xx={4} ok={5}" -f $c.client, $c.viewport, $c.framesEnd, $c.pageErrors.Count, $c.failed5xx.Count, $c.ok)
                    }
                }
            }
            if ($j.leak) {
                $lines += ("- leak delta (round1 vs last): handles={0} threads={1} goroutines={2} wsMB={3}" -f $j.leak.handlesDelta, $j.leak.threadsDelta, $j.leak.goroutinesDelta, $j.leak.wsDeltaMB)
            }
            if ($j.errLog) {
                $lines += ("- err log lines: {0} -> {1} (new error-pattern hits: {2})" -f $j.errLog.before, $j.errLog.after, $j.errLog.newErrHits)
            }
            $lines += ""
        } catch {
            $lines += ("## {0} (parse error: {1})" -f $f.Name, $_.Exception.Message)
            $lines += ""
        }
    }
    $lines += "## Artifacts"
    foreach ($f in (Get-ChildItem $OutDir -ErrorAction SilentlyContinue)) { $lines += ("- {0} ({1:N0} bytes)" -f $f.Name, $f.Length) }
    $lines | Out-File (Join-Path $OutDir "stability-report.md") -Encoding utf8
    Log ("report written: {0}" -f (Join-Path $OutDir "stability-report.md"))
}

# ---------------------------------------------------------------------------
# Main dispatch
# ---------------------------------------------------------------------------
$results = [ordered]@{}
$scenarios = @()
switch ($Scenario) {
    "hide300" { $scenarios += "hide" }
    "routes500" { $scenarios += "routes" }
    "settings" { $scenarios += "settings" }
    "sse20" { $scenarios += "sse" }
    "clients3" { $scenarios += "clients" }
    "window50" { $scenarios += "window" }
    "background" { $scenarios += "background" }
    "report" { Write-Report; exit 0 }
    "all" { $scenarios += @("hide","routes","settings","sse","clients","window") }
    default { Write-Host "unknown scenario: $Scenario"; exit 2 }
}

$overall = $true
foreach ($s in $scenarios) {
    switch ($s) {
        "hide" { $results.hide = Run-Hide }
        "routes" { $results.routes = Run-Routes }
        "settings" { $results.settings = Run-Settings }
        "sse" { $results.sse = Run-Sse }
        "clients" { $results.clients = Run-Clients }
        "window" { $results.window = Run-Window }
        "background" { $results.background = Run-Background }
    }
    if (-not $results[$s]) { $overall = $false }
}
Write-Report
Log ("overall: {0}" -f $(if ($overall) { "ALL PASS" } else { "SOME FAIL" }))
exit $(if ($overall) { 0 } else { 1 })
