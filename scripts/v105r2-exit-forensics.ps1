# v105r2-exit-forensics.ps1 - exit investigation forensics wrapper (Agent E
# for Agent B, v1.0.5 R2 contract S3: occasional-exit investigation).
#
# Launches TokenMonitor under a wrapper that captures EVERY exit signal:
#   1. TM_EXIT_FILE  - B's main() writes "exit code + reason" there on the
#                      instrumented paths (0=normal, 1=launch error, 2=panic
#                      with stack on stderr). WebView2-internal paths BYPASS
#                      it (COM error -> "[WebView2 Error]" on STDOUT + exit 1;
#                      browser process crash -> os.Exit(-1) = 4294967295),
#                      which is exactly why this wrapper also redirects
#                      stdout+stderr to files and reads the process exit code.
#   2. Process exit code via Start-Process -PassThru + WaitForExit + Refresh.
#   3. Get-WinEvent Application log entries inside the run window
#      (AppCrash / Application Error / .NET Runtime / Windows Error Reporting /
#      anything mentioning WebView2 or TokenMonitor).
# Classification is a heuristic table (see $classification map in the output);
# B's report owns the authoritative five-class verdict table.
#
# Exit actions (-ExitAction):
#   wait        wait for a natural/external exit (up to -WaitSeconds)
#   kill        Stop-Process -Force after -RunSeconds (external termination)
#   endsession  PostMessage WM_QUERYENDSESSION to the tray window (B's Exit
#               flow) after -RunSeconds - exercises the tray-quit path
#   wmclose     WM_CLOSE to the main window after -RunSeconds (close_to_tray
#               or real exit depending on config)
#
# Usage:
#   powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v105r2-exit-forensics.ps1 `
#       -RunSeconds 30 -ExitAction kill -Repeat 5
#   (repeat runs hunt the occasional exit; each run writes its own JSON)
# ASCII only. Exit 0 = wrapper ran (classification is data, not a gate).
param(
    [string]$Exe = "",
    [string]$WorkDir = "",
    [int]$Port = 9196,
    [string]$Instance = "v105r2xf",
    [int]$RunSeconds = 20,
    [ValidateSet("wait", "kill", "endsession", "wmclose")]
    [string]$ExitAction = "kill",
    [int]$WaitSeconds = 300,
    [int]$Repeat = 1,
    [string]$OutDir = "",
    [switch]$KeepData
)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }
if ($Exe -eq "") { $Exe = Join-Path $repo "tmp\v105r2\TokenMonitor.exe" }
if (-not [System.IO.Path]::IsPathRooted($Exe)) { $Exe = Join-Path $repo $Exe }
if ($OutDir -eq "") { $OutDir = Join-Path $repo "shots\v105r2-stability" }
if (-not [System.IO.Path]::IsPathRooted($OutDir)) { $OutDir = Join-Path $repo $OutDir }
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Force -Path $OutDir | Out-Null }
if (-not (Test-Path $Exe)) { Write-Host "ERROR: exe not found: $Exe"; exit 2 }

Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public class TMExit32 {
  [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr hWnd, uint msg, IntPtr wParam, IntPtr lParam);
  [DllImport("user32.dll")] public static extern bool IsWindow(IntPtr hWnd);
  [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr hWnd);
  [DllImport("user32.dll")] public static extern int GetClassName(IntPtr hWnd, System.Text.StringBuilder buf, int max);
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint pid);
  [DllImport("user32.dll")] public static extern bool EnumWindows(EnumWindowsProc cb, IntPtr lParam);
  public delegate bool EnumWindowsProc(IntPtr hWnd, IntPtr lParam);
}
"@

function Find-WindowByClassAndPid([string]$className, [int]$expectPid) {
    $script:FoundHwnd = [IntPtr]::Zero
    $cb = [TMExit32+EnumWindowsProc]{
        param($hWnd, $lParam)
        $sb = New-Object System.Text.StringBuilder 256
        [void][TMExit32]::GetClassName($hWnd, $sb, 256)
        if ($sb.ToString() -eq $className) {
            $pid2 = 0
            [void][TMExit32]::GetWindowThreadProcessId($hWnd, [ref]$pid2)
            if ($pid2 -eq $expectPid) { $script:FoundHwnd = $hWnd; return $false }
        }
        return $true
    }
    [void][TMExit32]::EnumWindows($cb, [IntPtr]::Zero)
    return $script:FoundHwnd
}

function Find-VisibleWindowOfPid([int]$expectPid) {
    $script:FoundHwnd = [IntPtr]::Zero
    $cb = [TMExit32+EnumWindowsProc]{
        param($hWnd, $lParam)
        $pid2 = 0
        [void][TMExit32]::GetWindowThreadProcessId($hWnd, [ref]$pid2)
        if ($pid2 -eq $expectPid -and [TMExit32]::IsWindowVisible($hWnd)) { $script:FoundHwnd = $hWnd; return $false }
        return $true
    }
    [void][TMExit32]::EnumWindows($cb, [IntPtr]::Zero)
    return $script:FoundHwnd
}

function Get-EventWindowEntries([datetime]$start, [datetime]$end) {
    $entries = @()
    try {
        $evts = Get-WinEvent -FilterHashtable @{ LogName = "Application"; StartTime = $start; EndTime = $end } -ErrorAction Stop
        foreach ($e in $evts) {
            $msg = [string]$e.Message
            $prov = [string]$e.ProviderName
            $interesting = ($prov -match "Application Error|Windows Error Reporting|\.NET Runtime") -or
                           ($msg -match "TokenMonitor|WebView2|msedgewebview2")
            if (-not $interesting) { continue }
            $entries += [ordered]@{
                time       = $e.TimeCreated.ToString("s")
                provider   = $prov
                id         = $e.Id
                level      = [string]$e.LevelDisplayName
                message    = ($msg -replace "\s+", " ").Substring(0, [Math]::Min(500, $msg.Length))
            }
        }
    } catch {
        # no entries / log inaccessible: record the reason instead of failing
        $entries += [ordered]@{ time = ""; provider = "(query)"; id = 0; level = ""; message = ("Get-WinEvent: " + $_.Exception.Message) }
    }
    return $entries
}

function Classify-Exit($exitCode, $exited, $exitFileInfo, $stdoutTail, $events, $scriptKilled) {
    if ($scriptKilled) { return "external_termination(script Stop-Process)" }
    if (-not $exited) { return "timeout_without_exit(wrapper gave up after WaitSeconds)" }
    # Agent B finding: with a detached wrapper $proc.ExitCode can come back
    # EMPTY even though the process exited -> TM_EXIT_FILE is authoritative;
    # an empty process code with an exit file is "exited, code from file".
    if ($null -eq $exitCode) {
        if ($exitFileInfo.exists) {
            $m = [regex]::Match([string]$exitFileInfo.content, '^(\d+)')
            if ($m.Success) {
                $fileCode = [int]$m.Groups[1].Value
                if ($fileCode -eq 0) { return "normal_exit (reason: " + $exitFileInfo.content + "; process code EMPTY - known wrapper quirk)" }
                if ($fileCode -eq 2) { return "panic_top_level_recover (stack on stderr; process code EMPTY)" }
                return "exit_${fileCode}_per_exit_file (reason: " + $exitFileInfo.content + "; process code EMPTY)"
            }
            return "exited_code_unknown_but_exit_file_present: " + $exitFileInfo.content
        }
        return "exited_code_unknown (process code EMPTY and no TM_EXIT_FILE)"
    }
    $hasWer = @($events | Where-Object { $_.provider -match "Application Error|Windows Error Reporting" }).Count -gt 0
    if ($exitCode -eq 0) { return "normal_exit" + $(if ($exitFileInfo.exists) { " (reason: " + $exitFileInfo.content + ")" } else { "" }) }
    if ($exitCode -eq 2) { return "panic_top_level_recover (stack on stderr)" }
    if ($exitCode -eq 1) {
        if ($exitFileInfo.exists) { return "exit_1_with_exit_file (reason: " + $exitFileInfo.content + ")" }
        if ($stdoutTail -match "WebView2 Error") { return "webview2_com_error (stdout '[WebView2 Error]', bypasses TM_EXIT_FILE)" }
        return "exit_1_unknown (no exit file, no WebView2 marker on stdout)"
    }
    if ($exitCode -eq 4294967295 -or $exitCode -eq -1) { return "browser_process_crash (os.Exit(-1) via wails, bypasses TM_EXIT_FILE)" }
    $suffix = if ($hasWer) { " + WER Application Error event in window" } else { "" }
    return "unclassified_exit_code=$exitCode$suffix"
}

for ($run = 1; $run -le $Repeat; $run++) {
    $appdata = Join-Path $repo ("tmp\" + $Instance + "-appdata")
    if ($Repeat -gt 1) { $appdata = Join-Path $repo ("tmp\" + $Instance + "-appdata-run" + $run) }
    $cfgDir = Join-Path $appdata "TokenMonitor"
    if (-not (Test-Path $cfgDir)) { New-Item -ItemType Directory -Force -Path $cfgDir | Out-Null }
    $cfgPath = Join-Path $cfgDir "config.json"
    $cfg = [ordered]@{
        demo_mode = $false
        engine = [ordered]@{ type = "basalt"; base_url = "http://127.0.0.1:9091" }
        collection = [ordered]@{ engine_interval_ms = 1000; hardware_interval_ms = 2000; slots_interval_ms = 1000; request_retention_days = 30; history_retention_days = 366 }
        network = [ordered]@{ lan_enabled = $false; port = $Port; bind_address = "127.0.0.1" }
        appearance = [ordered]@{ theme = "light" }
        desktop = [ordered]@{ close_to_tray = $true; start_minimized = $false }
    }
    [System.IO.File]::WriteAllText($cfgPath, ($cfg | ConvertTo-Json -Depth 6), (New-Object System.Text.UTF8Encoding($false)))

    $exitFile = Join-Path $appdata "exit-info.txt"
    if (Test-Path $exitFile) { Remove-Item $exitFile -Force }
    $stdoutFile = Join-Path $appdata "stdout.log"
    $stderrFile = Join-Path $appdata "stderr.log"
    foreach ($f in @($stdoutFile, $stderrFile)) { if (Test-Path $f) { Remove-Item $f -Force } }

    $env:TM_INSTANCE = $Instance
    $env:APPDATA = $appdata
    $env:TM_EXIT_FILE = $exitFile

    Write-Host ("[run {0}/{1}] launching {2} (port {3}, appdata {4})" -f $run, $Repeat, $Exe, $Port, $appdata)
    $tLaunch = Get-Date
    $proc = Start-Process -FilePath $Exe -WorkingDirectory (Split-Path -Parent $Exe) -PassThru `
        -RedirectStandardOutput $stdoutFile -RedirectStandardError $stderrFile

    # wait for health so the run window is meaningful
    $healthy = $false
    for ($w = 0; $w -lt 60; $w++) {
        Start-Sleep -Milliseconds 500
        try { $h = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $Port) -TimeoutSec 2; if ($h.status) { $healthy = $true; break } } catch { }
    }
    if (-not $healthy) { Write-Host "[run $run] WARNING: health not ok within 30s (continuing anyway)" }

    $scriptKilled = $false
    $actionNote = ""
    if ($ExitAction -eq "wait") {
        Start-Sleep -Seconds $RunSeconds
        $actionNote = "waited $RunSeconds s then relied on natural exit (WaitSeconds cap $WaitSeconds)"
    } elseif ($ExitAction -eq "kill") {
        Start-Sleep -Seconds $RunSeconds
        $scriptKilled = $true
        Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
        $actionNote = "Stop-Process -Force after $RunSeconds s"
    } elseif ($ExitAction -eq "endsession") {
        Start-Sleep -Seconds $RunSeconds
        $tray = Find-WindowByClassAndPid "TokenMonitorTrayWindow" ([int]$proc.Id)
        if ($tray -ne [IntPtr]::Zero) {
            [void][TMExit32]::PostMessage($tray, 0x0011, [IntPtr]::Zero, [IntPtr]::Zero)  # WM_QUERYENDSESSION
            $actionNote = "WM_QUERYENDSESSION -> tray window after $RunSeconds s (tray-quit path)"
        } else {
            $scriptKilled = $true
            Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
            $actionNote = "tray window NOT found; fell back to Stop-Process -Force"
        }
    } elseif ($ExitAction -eq "wmclose") {
        Start-Sleep -Seconds $RunSeconds
        $main = Find-VisibleWindowOfPid ([int]$proc.Id)
        if ($main -ne [IntPtr]::Zero) {
            [void][TMExit32]::PostMessage($main, 0x0010, [IntPtr]::Zero, [IntPtr]::Zero)  # WM_CLOSE
            $actionNote = "WM_CLOSE -> main window after $RunSeconds s (close_to_tray=$($cfg.desktop.close_to_tray))"
        } else {
            $scriptKilled = $true
            Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
            $actionNote = "main window NOT found; fell back to Stop-Process -Force"
        }
    }

    $sw = [Diagnostics.Stopwatch]::StartNew()
    $exited = $proc.WaitForExit([Math]::Max($WaitSeconds * 1000, 15000))
    $sw.Stop()
    $proc.Refresh()
    $procCode = if ($exited) { $proc.ExitCode } else { $null }
    $exitCode = $procCode  # may be $null (wrapper quirk) - Classify-Exit handles it
    $tEnd = Get-Date

    Start-Sleep -Seconds 3  # let WER/event-log writes land
    $exitFileInfo = [ordered]@{ exists = (Test-Path $exitFile); content = "" }
    if ($exitFileInfo.exists) { $exitFileInfo.content = ((Get-Content $exitFile -Raw) -replace "\s+", " ").Trim() }
    $stdoutTail = ""
    $stderrTail = ""
    if (Test-Path $stdoutFile) { $stdoutTail = ((Get-Content $stdoutFile -Tail 40 -ErrorAction SilentlyContinue) -join " | ").Substring(0, [Math]::Min(2000, ((Get-Content $stdoutFile -Tail 40 -ErrorAction SilentlyContinue) -join " | ").Length)) }
    if (Test-Path $stderrFile) { $stderrTail = ((Get-Content $stderrFile -Tail 40 -ErrorAction SilentlyContinue) -join " | ").Substring(0, [Math]::Min(2000, ((Get-Content $stderrFile -Tail 40 -ErrorAction SilentlyContinue) -join " | ").Length)) }
    $events = Get-EventWindowEntries $tLaunch.AddSeconds(-5) $tEnd.AddSeconds(30)
    # Effective code for the JSON: process code when available, else the code
    # parsed from TM_EXIT_FILE (authoritative per Agent B), else null.
    $effCode = $procCode
    if ($null -eq $effCode -and $exitFileInfo.exists) {
        $m = [regex]::Match([string]$exitFileInfo.content, '^(\d+)')
        if ($m.Success) { $effCode = [int]$m.Groups[1].Value }
    }
    $classification = Classify-Exit $exitCode $exited $exitFileInfo $stdoutTail $events $scriptKilled

    $result = [ordered]@{
        run = $run
        launch = [ordered]@{
            exe = $Exe; appdata = $appdata; port = $Port; instance = $Instance
            tmExitFile = $exitFile; healthy = $healthy
            launchedAt = $tLaunch.ToString("s"); endedAt = $tEnd.ToString("s")
        }
        action = [ordered]@{ kind = $ExitAction; runSeconds = $RunSeconds; note = $actionNote; scriptKilled = $scriptKilled }
        exit = [ordered]@{
            exited = $exited; exitCode = $procCode; effectiveExitCode = $effCode; waitMs = [math]::Round($sw.Elapsed.TotalMilliseconds)
            exitFileInfo = $exitFileInfo
            stdoutTail = $stdoutTail
            stderrTail = $stderrTail
        }
        eventLog = [ordered]@{ windowStart = $tLaunch.AddSeconds(-5).ToString("s"); windowEnd = $tEnd.AddSeconds(30).ToString("s"); entries = @($events) }
        classification = $classification
        ts = (Get-Date).ToString("s")
    }
    $outName = if ($Repeat -gt 1) { "exit-forensics-run$run.json" } else { "exit-forensics.json" }
    $outPath = Join-Path $OutDir $outName
    ($result | ConvertTo-Json -Depth 8) | Out-File $outPath -Encoding utf8
    Write-Host ("[run {0}] exitCode={1} effCode={2} exited={3} class={4}" -f $run, $(if ($null -ne $procCode) { $procCode } else { "EMPTY" }), $(if ($null -ne $effCode) { $effCode } else { "?" }), $exited, $classification)
    Write-Host ("[run {0}] written: {1}" -f $run, $outPath)
    if (-not $KeepData) {
        # keep the appdata for post-mortem unless told to keep; remove only the
        # per-run data when repeating (the base run's data is kept by default)
        if ($Repeat -gt 1) {
            try { Remove-Item $appdata -Recurse -Force -ErrorAction SilentlyContinue } catch { }
        }
    }
}
exit 0
