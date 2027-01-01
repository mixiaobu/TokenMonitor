# v105r3-exit-regression.ps1 - v1.0.5 R3 tray-exit regression (Agent B).
#
# 20 rounds of REAL launch -> exit-trigger -> verified exit -> relaunch
# (window50-style, contract R3 task 2). Two exit triggers, alternating:
#   - odd rounds : WM_QUERYENDSESSION posted to the tray window (the proven
#                  R2 window50 trigger; exercises tray wndProc -> Exit cb ->
#                  quitApp -> runtime.Quit -> OnBeforeClose -> wails.Run
#                  return -> shutdownStack).
#   - even rounds: tray MENU exit. WM_CONTEXTMENU pops the menu (TrackPopupMenu
#                  blocks the tray message pump), then VK_UP selects the LAST
#                  item ("Exit"; menu navigation wraps, so UP lands on Exit
#                  from any selection state) and VK_RETURN activates it. If the
#                  injected keys never reach the menu pump, the round falls
#                  back to WM_QUERYENDSESSION after 12s and records which
#                  trigger actually fired.
#
# Per-round pass criteria:
#   - process exited within the timeout;
#   - TM_EXIT_FILE starts with "0 " (authoritative per R2 finding: the PS
#     process code can come back EMPTY through wrappers);
#   - the cmd.exe wrapper's own exit code is 0 (reliable, unredirected);
#   - the listen port is released afterwards.
#
# Usage (repo root, PS 5.1):
#   powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v105r3-exit-regression.ps1
# NOTE: the EXE must be built with -tags production (plain go build pops the
# wails build-tags MessageBox and blocks; see README §build).
# ASCII only. Exit 0 = all rounds passed.
param(
    [int]$Rounds = 20,
    [int]$Port = 9212,
    [string]$Instance = "v105r3x",
    [string]$Exe = "",
    [string]$OutDir = "",
    [int]$ExitTimeoutSec = 30
)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }
if ($Exe -eq "") { $Exe = Join-Path $repo "tmp\v105r3\TokenMonitor.exe" }
if (-not [System.IO.Path]::IsPathRooted($Exe)) { $Exe = Join-Path $repo $Exe }
if ($OutDir -eq "") { $OutDir = Join-Path $repo "shots\v105r3-exit" }
if (-not [System.IO.Path]::IsPathRooted($OutDir)) { $OutDir = Join-Path $repo $OutDir }
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Force -Path $OutDir | Out-Null }
if (-not (Test-Path $Exe)) { Write-Host "ERROR: exe not found: $Exe"; exit 2 }

$script:Sw = [Diagnostics.Stopwatch]::StartNew()
function Log([string]$m) { Write-Host ("[{0:HH:mm:ss}] {1}" -f (Get-Date), $m) }
function Step([string]$m) {
    $line = "[{0:HH:mm:ss}] {1}" -f (Get-Date), $m
    Add-Content -Path (Join-Path $OutDir "exit-regression-steps.log") -Value $line -Encoding ascii
    Write-Host $line
}

# ---------------------------------------------------------------------------
# Win32 message injection (no cursor/keyboard needed).
# ---------------------------------------------------------------------------
Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public class TMR3Exit32 {
  [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr hWnd, uint msg, IntPtr wParam, IntPtr lParam);
  [DllImport("user32.dll")] public static extern bool IsWindow(IntPtr hWnd);
  [DllImport("user32.dll")] public static extern int GetClassName(IntPtr hWnd, System.Text.StringBuilder buf, int max);
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint pid);
  [DllImport("user32.dll")] public static extern bool EnumWindows(EnumWindowsProc cb, IntPtr lParam);
  public delegate bool EnumWindowsProc(IntPtr hWnd, IntPtr lParam);
}
"@

function Find-TrayWindow([int]$expectPid) {
    $script:FoundHwnd = [IntPtr]::Zero
    $cb = [TMR3Exit32+EnumWindowsProc]{
        param($hWnd, $lParam)
        $sb = New-Object System.Text.StringBuilder 256
        [void][TMR3Exit32]::GetClassName($hWnd, $sb, 256)
        if ($sb.ToString() -eq "TokenMonitorTrayWindow") {
            $pid2 = 0
            [void][TMR3Exit32]::GetWindowThreadProcessId($hWnd, [ref]$pid2)
            if ($pid2 -eq $expectPid) { $script:FoundHwnd = $hWnd; return $false }
        }
        return $true
    }
    [void][TMR3Exit32]::EnumWindows($cb, [IntPtr]::Zero)
    return $script:FoundHwnd
}

function Resolve-ListenerPid([int]$port) {
    $c = Get-NetTCPConnection -LocalPort $port -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($c) { return [int]$c.OwningProcess }
    return 0
}

# ---------------------------------------------------------------------------
# Isolated appdata (shared across rounds like a real user profile).
# ---------------------------------------------------------------------------
$appdata = Join-Path $repo ("tmp\" + $Instance + "-appdata")
$cfgDir = Join-Path $appdata "TokenMonitor"
if (-not (Test-Path $cfgDir)) { New-Item -ItemType Directory -Force -Path $cfgDir | Out-Null }
$cfgPath = Join-Path $cfgDir "config.json"
$cfg = [ordered]@{
    demo_mode   = $false
    engine      = [ordered]@{ type = "basalt"; base_url = "http://127.0.0.1:9091" }
    collection  = [ordered]@{ engine_interval_ms = 1000; hardware_interval_ms = 2000; slots_interval_ms = 1000; request_retention_days = 30; history_retention_days = 366 }
    network     = [ordered]@{ lan_enabled = $false; port = $Port; bind_address = "127.0.0.1" }
    appearance  = [ordered]@{ theme = "light" }
    desktop     = [ordered]@{ close_to_tray = $true; start_minimized = $false }
}
[System.IO.File]::WriteAllText($cfgPath, ($cfg | ConvertTo-Json -Depth 6), (New-Object System.Text.UTF8Encoding($false)))

$env:TM_INSTANCE = $Instance
$env:APPDATA = $appdata
$exitFile = Join-Path $appdata "exit-info.txt"
$env:TM_EXIT_FILE = $exitFile

$rows = @()
$allOk = $true
for ($round = 1; $round -le $Rounds; $round++) {
    $r = [ordered]@{ round = $round }
    Step ("exit-regression round {0}/{1}: begin" -f $round, $Rounds)

    # 0. safety: the port must be free before launch (a stuck previous round
    #    would otherwise make the new instance pop the port-in-use MessageBox;
    #    a second instance would also exit via the single-instance gate and
    #    confuse the round).
    $prevPid = Resolve-ListenerPid $Port
    if ($prevPid -ne 0) {
        Step "round ${round}: port $Port still held by pid $prevPid - killing"
        Stop-Process -Id $prevPid -Force -ErrorAction SilentlyContinue
        Start-Sleep -Milliseconds 800
    }

    # 1. launch via a cmd.exe wrapper: PS 5.1 Start-Process with
    #    -RedirectStandard* leaves $proc.ExitCode EMPTY after exit (R2
    #    finding), so the wrapper's own unredirected process gives a reliable
    #    exit code while cmd does the redirection. TM_EXIT_FILE stays the
    #    authoritative source (R2 Agent B finding).
    if (Test-Path $exitFile) { Remove-Item $exitFile -Force }
    $logOut = Join-Path $appdata ("r3exit-round-{0}.out" -f $round)
    $logErr = Join-Path $appdata ("r3exit-round-{0}.err" -f $round)
    $cmdArgs = "/c " + $Exe + " > " + $logOut + " 2> " + $logErr
    $proc = Start-Process cmd.exe -ArgumentList $cmdArgs -WorkingDirectory (Split-Path -Parent $Exe) -PassThru -WindowStyle Hidden

    # 2. wait for health.
    $healthy = $false
    for ($w = 0; $w -lt 40; $w++) {
        Start-Sleep -Milliseconds 500
        try {
            $h = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $Port) -TimeoutSec 2
            if ($h.status) { $healthy = $true; break }
        } catch { }
    }
    $r.launchHealthy = $healthy
    if (-not $healthy) {
        $r.error = "health timeout"; $rows += [pscustomobject]$r; $allOk = $false
        Step "round ${round}: FAIL (health timeout)"
        try { $proc.Kill() } catch { }
        break
    }
    $appPid = Resolve-ListenerPid $Port
    Step "round ${round}: healthy (wrapper pid=$($proc.Id) app pid=$appPid)"

    # 3. wait for the tray window (OnStartup may finish late).
    $trayHwnd = [IntPtr]::Zero
    for ($w = 0; $w -lt 30; $w++) {
        $trayHwnd = Find-TrayWindow $appPid
        if ($trayHwnd -ne [IntPtr]::Zero) { break }
        Start-Sleep -Milliseconds 500
    }
    $r.trayFound = ($trayHwnd -ne [IntPtr]::Zero)
    if (-not $r.trayFound) {
        $r.error = "tray window not found"; $rows += [pscustomobject]$r; $allOk = $false
        Step "round ${round}: FAIL (tray window not found, pid=$appPid)"
        try { $proc.Kill() } catch { }; try { Stop-Process -Id $appPid -Force -ErrorAction SilentlyContinue } catch { }
        break
    }

    # 4. exit trigger.
    $trigger = ""
    $posted = $false
    if ($round % 2 -eq 1) {
        $posted = [TMR3Exit32]::PostMessage($trayHwnd, 0x0011, [IntPtr]::Zero, [IntPtr]::Zero)  # WM_QUERYENDSESSION
        $trigger = "wm-queryendsession"
    } else {
        # Tray MENU exit: pop the menu, drive it with injected keys.
        # VK_UP from any selection state lands on the LAST item ("Exit":
        # menu navigation wraps and the separator is skipped); VK_RETURN
        # activates. WM_KEYDOWN lParam = scan<<16 | transition(1=down).
        $posted = [TMR3Exit32]::PostMessage($trayHwnd, 0x007B, [IntPtr]::Zero, [IntPtr]::Zero)  # WM_CONTEXTMENU
        Start-Sleep -Milliseconds 400
        # WM_KEYDOWN lParam: scan<<16 | flags(bit24=E0 extended) | transition(1=down).
        # VK_UP: scan 0xC8 + E0; VK_RETURN: scan 0x1C (menu help keys off wParam).
        [void][TMR3Exit32]::PostMessage($trayHwnd, 0x0100, [IntPtr]0x26, [IntPtr]0x01C80001)    # VK_UP
        Start-Sleep -Milliseconds 150
        [void][TMR3Exit32]::PostMessage($trayHwnd, 0x0100, [IntPtr]0x0D, [IntPtr]0x001C0001)    # VK_RETURN
        $trigger = "tray-menu(try)"
    }
    Step "round ${round}: trigger=$trigger posted=$posted tray=$trayHwnd"

    # 5. wait for exit (menu rounds: 12s for the keys, then WM_QUERYENDSESSION
    #    fallback so a broken key injection can never wedge the round).
    $tExit = [Diagnostics.Stopwatch]::StartNew()
    $exited = $false
    $menuBudget = $(if ($round % 2 -eq 0) { 12 } else { $ExitTimeoutSec })
    while ($tExit.Elapsed.TotalSeconds -lt $menuBudget) {
        $exited = $proc.WaitForExit(1000)
        if ($exited) { break }
    }
    if (-not $exited -and $round % 2 -eq 0) {
        Step "round ${round}: menu keys did not exit within ${menuBudget}s - WM_QUERYENDSESSION fallback"
        [void][TMR3Exit32]::PostMessage($trayHwnd, 0x0011, [IntPtr]::Zero, [IntPtr]::Zero)
        $trigger = "tray-menu->endsession-fallback"
        while ($tExit.Elapsed.TotalSeconds -lt $ExitTimeoutSec) {
            $exited = $proc.WaitForExit(1000)
            if ($exited) { break }
        }
    }
    if (-not $exited) {
        Step "round ${round}: did NOT exit within ${ExitTimeoutSec}s - killing"
        try { $proc.Kill() } catch { }
        try { Stop-Process -Id $appPid -Force -ErrorAction SilentlyContinue } catch { }
        $exited = $proc.WaitForExit(5000)
    }
    $tExit.Stop()
    $proc.Refresh()

    # 6. verdict data. TM_EXIT_FILE is authoritative (R2 Agent B finding).
    $fileCode = -1
    $fileReason = ""
    if (Test-Path $exitFile) {
        $content = (Get-Content $exitFile -Raw).Trim()
        $fileReason = $content
        $m = [regex]::Match($content, '^(\d+)')
        if ($m.Success) { $fileCode = [int]$m.Groups[1].Value }
    }
    Start-Sleep -Milliseconds 300  # let the listener socket fully close
    $portClosed = -not [bool](Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue)

    $r.exitMethod = $trigger
    $r.exited = $exited
    $r.wrapperExitCode = $proc.ExitCode
    $r.exitFileCode = $fileCode
    $r.exitFileReason = $fileReason
    $r.exitWaitMs = [math]::Round($tExit.Elapsed.TotalMilliseconds)
    $r.portClosed = $portClosed
    # Pass = exited + authoritative exit file says 0 + wrapper code 0 (when
    # present) + port released. The wrapper code may legitimately be empty
    # only for the direct-Start-Process quirk; the cmd wrapper must give 0.
    $codeOk = ($fileCode -eq 0) -and ($(if ($null -eq $proc.ExitCode) { $true } else { $proc.ExitCode -eq 0 }))
    $r.ok = ($r.launchHealthy -and $r.trayFound -and $exited -and $codeOk -and $portClosed)
    if (-not $r.ok) { $allOk = $false }
    $rows += [pscustomobject]$r
    Log ("  round {0}/{1}: trigger={2} exited={3} fileCode={4} wrapperCode={5} wait={6}ms portClosed={7} => {8}" -f `
        $round, $Rounds, $trigger, $exited, $fileCode, $(if ($null -eq $proc.ExitCode) { "EMPTY" } else { $proc.ExitCode }), $r.exitWaitMs, $portClosed, $(if ($r.ok) { "OK" } else { "FAIL" }))
    Start-Sleep -Milliseconds 500
}
$script:Sw.Stop()

# ---------------------------------------------------------------------------
# Report.
# ---------------------------------------------------------------------------
$csv = @("round,launchHealthy,trayFound,exitMethod,exited,wrapperExitCode,exitFileCode,exitFileReason,exitWaitMs,portClosed,ok")
foreach ($r in $rows) {
    $csv += ("{0},{1},{2},{3},{4},{5},{6},{7},{8},{9},{10}" -f `
        $r.round, $r.launchHealthy, $r.trayFound, $r.exitMethod, $r.exited, `
        $(if ($null -eq $r.wrapperExitCode) { "" } else { $r.wrapperExitCode }), `
        $r.exitFileCode, ('"' + ([string]$r.exitFileReason -replace '["\r\n]+', " ") + '"'), `
        $r.exitWaitMs, $r.portClosed, $r.ok)
}
$csv | Out-File (Join-Path $OutDir "exit-regression.csv") -Encoding ascii

$byTrigger = @{}
foreach ($r in $rows) {
    $k = [string]$r.exitMethod
    if (-not $byTrigger.Contains($k)) { $byTrigger[$k] = @{ n = 0; ok = 0 } }
    $byTrigger[$k].n++
    if ($r.ok) { $byTrigger[$k].ok++ }
}
$result = [ordered]@{
    rounds      = $Rounds
    completed   = $rows.Count
    allOk       = $allOk
    pass        = ($allOk -and $rows.Count -eq $Rounds)
    byTrigger   = $byTrigger
    elapsedSec  = [math]::Round($script:Sw.Elapsed.TotalSeconds, 1)
    ts          = (Get-Date).ToString("s")
}
($result | ConvertTo-Json -Depth 6) | Out-File (Join-Path $OutDir "exit-regression.json") -Encoding utf8
Log ("exit-regression result: {0}/{1} rounds => {2} (elapsed {3}s)" -f `
    $rows.Count, $Rounds, $(if ($result.pass) { "PASS" } else { "FAIL" }), $result.elapsedSec)
foreach ($k in $byTrigger.Keys) {
    Log ("  trigger {0}: {1}/{2} ok" -f $k, $byTrigger[$k].ok, $byTrigger[$k].n)
}
exit $(if ($result.pass) { 0 } else { 1 })
