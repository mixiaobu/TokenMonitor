# v105r2-exitprobe.ps1 - one-off diagnostic: which exit link of the chain
# WM_QUERYENDSESSION -> tray wndProc -> quitApp -> runtime.Quit -> OnBeforeClose
# -> wails.Run returns -> shutdownStack is broken? (Agent E, v1.0.5 R2 §3).
#
# TEST B: close_to_tray=FALSE + WM_CLOSE -> main window (bypasses the tray
#         entirely; proves OnBeforeClose -> wails.Run return -> shutdown).
# TEST A2: WM_QUERYENDSESSION -> tray window (the window50 exit trigger),
#          with a proper wait for tray creation (OnStartup may finish late).
# ASCII only.
param([int]$PortA = 9203, [int]$PortB = 9202)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
$exe = Join-Path $repo "tmp\v105r2\TokenMonitor.exe"

Add-Type -TypeDefinition @"
using System;using System.Runtime.InteropServices;
public class TMExitProbe {
  [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr hWnd, uint msg, IntPtr wParam, IntPtr lParam);
  [DllImport("user32.dll")] public static extern bool IsWindow(IntPtr hWnd);
  [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr hWnd);
  [DllImport("user32.dll")] public static extern int GetClassName(IntPtr hWnd, System.Text.StringBuilder buf, int max);
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint pid);
  [DllImport("user32.dll")] public static extern bool EnumWindows(EnumWindowsProc cb, IntPtr lParam);
  public delegate bool EnumWindowsProc(IntPtr hWnd, IntPtr lParam);
}
"@

function Find-Win([string]$mode, [int]$pid2) {
    # mode: 'tray' = class matches *Tray*, '!tray' = class does NOT match *Tray*
    $script:F = [IntPtr]::Zero
    $cb = [TMExitProbe+EnumWindowsProc]{
        param($h, $l)
        $p = 0
        [void][TMExitProbe]::GetWindowThreadProcessId($h, [ref]$p)
        if ($p -eq $pid2) {
            $sb = New-Object System.Text.StringBuilder 256
            [void][TMExitProbe]::GetClassName($h, $sb, 256)
            $c = $sb.ToString()
            $isTray = $c -match 'Tray'
            if (($mode -eq 'tray' -and $isTray) -or ($mode -eq '!tray' -and -not $isTray)) {
                $script:F = $h
                return $false
            }
        }
        return $true
    }
    [void][TMExitProbe]::EnumWindows($cb, [IntPtr]::Zero)
    return $script:F
}

function List-Wins([int]$pid2) {
    $script:L = @()
    $cb = [TMExitProbe+EnumWindowsProc]{
        param($h, $l)
        $p = 0
        [void][TMExitProbe]::GetWindowThreadProcessId($h, [ref]$p)
        if ($p -eq $pid2) {
            $sb = New-Object System.Text.StringBuilder 256
            [void][TMExitProbe]::GetClassName($h, $sb, 256)
            $script:L += ("hwnd={0} class={1} vis={2}" -f $h, $sb.ToString(), [TMExitProbe]::IsWindowVisible($h))
        }
        return $true
    }
    [void][TMExitProbe]::EnumWindows($cb, [IntPtr]::Zero)
    return $script:L
}

function Start-App([string]$tag, [int]$port, [bool]$closeToTray, [bool]$startMin) {
    $ad = Join-Path $repo ("tmp\v105r2-exitprobe-" + $tag + "-appdata")
    Remove-Item $ad -Recurse -Force -ErrorAction SilentlyContinue
    New-Item -ItemType Directory -Force -Path (Join-Path $ad "TokenMonitor") | Out-Null
    $cfg = '{"demo_mode":false,"engine":{"type":"basalt","base_url":"http://127.0.0.1:9091"},"collection":{"engine_interval_ms":1000,"hardware_interval_ms":2000,"slots_interval_ms":1000,"request_retention_days":30,"history_retention_days":366},"network":{"lan_enabled":false,"port":' + $port + ',"bind_address":"127.0.0.1"},"appearance":{"theme":"light"},"desktop":{"close_to_tray":' + ($(if ($closeToTray) { "true" } else { "false" })) + ',"start_minimized":' + ($(if ($startMin) { "true" } else { "false" })) + '}}'
    [System.IO.File]::WriteAllText((Join-Path $ad "TokenMonitor\config.json"), $cfg, (New-Object System.Text.UTF8Encoding($false)))
    $env:TM_INSTANCE = "v105r2x" + $tag
    $env:APPDATA = $ad
    $env:TM_EXIT_FILE = (Join-Path $ad "exit-info.txt")
    Remove-Item $env:TM_EXIT_FILE -ErrorAction SilentlyContinue
    $proc = Start-Process $exe -PassThru -RedirectStandardOutput (Join-Path $ad "out.log") -RedirectStandardError (Join-Path $ad "err.log")
    for ($w = 0; $w -lt 40; $w++) {
        Start-Sleep -Milliseconds 500
        try { $h = Invoke-RestMethod ("http://127.0.0.1:" + $port + "/api/v1/health") -TimeoutSec 2; if ($h.status) { break } } catch { }
    }
    Start-Sleep -Seconds 5  # let OnStartup (tray creation) finish
    return [pscustomobject]@{ proc = $proc; appdata = $ad }
}

"=== TEST B: close_to_tray=FALSE + WM_CLOSE -> main ==="
$b = Start-App "b" $PortB $false $false
$main = Find-Win '!tray' ([int]$b.proc.Id)
"main hwnd=$main"
List-Wins ([int]$b.proc.Id) | ForEach-Object { "  $_" }
$sw = [Diagnostics.Stopwatch]::StartNew()
if ($main -ne [IntPtr]::Zero) { [void][TMExitProbe]::PostMessage($main, 0x0010, [IntPtr]::Zero, [IntPtr]::Zero) }
$exited = $false
while ($sw.Elapsed.TotalSeconds -lt 25) { $exited = $b.proc.WaitForExit(1000); if ($exited) { break } }
$sw.Stop(); $b.proc.Refresh()
"B: exited=$exited after $([int]$sw.Elapsed.TotalSeconds)s exitcode=$(if ($exited) { $b.proc.ExitCode } else { '-' }) exitfile=$(if (Test-Path (Join-Path $b.appdata 'exit-info.txt')) { Get-Content (Join-Path $b.appdata 'exit-info.txt') -Raw } else { 'NONE' })"
if (-not $exited) { Stop-Process -Id $b.proc.Id -Force }
Get-Content (Join-Path $b.appdata "err.log") -Tail 3 -ErrorAction SilentlyContinue

""
"=== TEST A2: WM_QUERYENDSESSION -> tray ==="
$a = Start-App "a2" $PortA $true $true
$tray = Find-Win 'tray' ([int]$a.proc.Id)
"tray hwnd=$tray"
List-Wins ([int]$a.proc.Id) | ForEach-Object { "  $_" }
$sw2 = [Diagnostics.Stopwatch]::StartNew()
if ($tray -ne [IntPtr]::Zero) { [void][TMExitProbe]::PostMessage($tray, 0x0011, [IntPtr]::Zero, [IntPtr]::Zero) }
$exited2 = $false
while ($sw2.Elapsed.TotalSeconds -lt 25) { $exited2 = $a.proc.WaitForExit(1000); if ($exited2) { break } }
$sw2.Stop(); $a.proc.Refresh()
"A2: exited=$exited2 after $([int]$sw2.Elapsed.TotalSeconds)s exitcode=$(if ($exited2) { $a.proc.ExitCode } else { '-' }) exitfile=$(if (Test-Path (Join-Path $a.appdata 'exit-info.txt')) { Get-Content (Join-Path $a.appdata 'exit-info.txt') -Raw } else { 'NONE' })"
if (-not $exited2) { Stop-Process -Id $a.proc.Id -Force }
Get-Content (Join-Path $a.appdata "err.log") -Tail 3 -ErrorAction SilentlyContinue