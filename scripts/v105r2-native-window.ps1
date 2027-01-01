# v105r2-native-window.ps1 - native Wails window capture (Agent E, contract
# S10: "Windows native Wails window measured screenshots - NOT browser").
#
# Launches the release EXE (real Win32 wailsWindow), navigates its pages via
# UIA Invoke (fallback: PostMessage mouse at client coords), switches theme /
# engine-offline via the settings API, resizes via SetWindowPos, and captures
# each shot with Graphics.CopyFromScreen (physical pixels, window chrome
# included). Output: shots/v105r2-native/<tag>-<page>-<theme>-<size>[-offline].png
# + manifest.json. ASCII only.
param(
    [int]$Port = 9194,
    [string]$Instance = "v105r2nat",
    [string]$Exe = "",
    [string]$EngineUrl = "http://127.0.0.1:9091",
    [string]$OutDir = "",
    [string]$Tag = "native",
    [switch]$SkipOffline
)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }
if ($Exe -eq "") { $Exe = Join-Path $repo "tmp\v105r2\TokenMonitor.exe" }
if ($OutDir -eq "") { $OutDir = Join-Path $repo "shots\v105r2-native" }
if (-not [System.IO.Path]::IsPathRooted($OutDir)) { $OutDir = Join-Path $repo $OutDir }
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Force -Path $OutDir | Out-Null }
if (-not (Test-Path $Exe)) { Write-Host "ERROR: exe not found $Exe"; exit 2 }
function Log([string]$m) { Write-Host ("[{0:HH:mm:ss}] {1}" -f (Get-Date), $m) }

Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public class TMNat32 {
  [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr hWnd, out RECT rect);
  [DllImport("user32.dll")] public static extern bool SetWindowPos(IntPtr hWnd, IntPtr after, int x, int y, int cx, int cy, uint flags);
  [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr hWnd, uint msg, IntPtr wParam, IntPtr lParam);
  [DllImport("user32.dll")] public static extern bool ScreenToClient(IntPtr hWnd, ref POINT p);
  [DllImport("user32.dll")] public static extern int GetClassName(IntPtr hWnd, System.Text.StringBuilder buf, int max);
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint pid);
  [DllImport("user32.dll")] public static extern bool EnumWindows(EnumWindowsProc cb, IntPtr lParam);
  [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr hWnd);
  public delegate bool EnumWindowsProc(IntPtr hWnd, IntPtr lParam);
  [StructLayout(LayoutKind.Sequential)] public struct RECT { public int Left, Top, Right, Bottom; }
  [StructLayout(LayoutKind.Sequential)] public struct POINT { public int X, Y; }
}
"@
Add-Type -AssemblyName UIAutomationClient
Add-Type -AssemblyName UIAutomationTypes
Add-Type -AssemblyName System.Drawing

function Find-WailsWindow([int]$expectPid) {
    $script:F = [IntPtr]::Zero
    $cb = [TMNat32+EnumWindowsProc]{
        param($h, $l)
        $p = 0
        [void][TMNat32]::GetWindowThreadProcessId($h, [ref]$p)
        if ($p -eq $expectPid -and [TMNat32]::IsWindowVisible($h)) {
            $sb = New-Object System.Text.StringBuilder 256
            [void][TMNat32]::GetClassName($h, $sb, 256)
            if ($sb.ToString() -eq 'wailsWindow') { $script:F = $h; return $false }
        }
        return $true
    }
    [void][TMNat32]::EnumWindows($cb, [IntPtr]::Zero)
    return $script:F
}

function Get-WindowRect([IntPtr]$hwnd) {
    $r = New-Object TMNat32+RECT
    [void][TMNat32]::GetWindowRect($hwnd, [ref]$r)
    return $r
}

# Find the UIA element for a Win32 HWND: RootElement.Children only exposes
# VISIBLE windows, and a ProcessId condition proved unreliable with several
# TokenMonitor instances alive - match NativeWindowHandle instead.
function Find-UiaWindow([IntPtr]$hwnd) {
    try {
        $root = [System.Windows.Automation.AutomationElement]::RootElement
        $tops = $root.FindAll([System.Windows.Automation.TreeScope]::Children,
            [System.Windows.Automation.Condition]::TrueCondition)
        $hn = [int64]$hwnd
        foreach ($el in $tops) {
            if ([int64]$el.Current.NativeWindowHandle -eq $hn) { return $el }
        }
    } catch { }
    return $null
}

# Navigate the SPA inside the native window: UIA Invoke on the nav Hyperlink,
# or PostMessage mouse click at the item's client coordinates. Nav labels are
# unique per ControlType.Hyperlink (page content reuses some names as Text -
# e.g. "概览" exists as both nav link and page header text).
function Invoke-Nav([IntPtr]$hwnd, [System.Windows.Automation.AutomationElement]$win, [string]$pageName) {
    try {
        # WebView2 builds its accessibility tree LAZILY, and PropertyCondition
        # searches proved unreliable against web-content elements (FindFirst
        # with Name/ControlType conditions returned nothing while the same
        # elements were visible via FindAll(TrueCondition) + managed filter -
        # verified 2027-01-01). So: enumerate descendants and filter in code,
        # retrying while the tree builds.
        $el = $null
        for ($retry = 0; $retry -lt 20; $retry++) {
            $desc = $win.FindAll([System.Windows.Automation.TreeScope]::Descendants,
                [System.Windows.Automation.Condition]::TrueCondition)
            foreach ($d in $desc) {
                if ([string]$d.Current.Name -eq $pageName -and
                    [string]$d.Current.ControlType.ProgrammaticName -eq 'ControlType.Hyperlink') {
                    $el = $d; break
                }
            }
            if (-not $el) {
                foreach ($d in $desc) {
                    if ([string]$d.Current.Name -eq $pageName) { $el = $d; break }
                }
            }
            if ($el) { break }
            Start-Sleep -Milliseconds 500
        }
        if ($el) {
            $pat = $null
            if ($el.TryGetCurrentPattern([System.Windows.Automation.InvokePattern]::Pattern, [ref]$pat)) {
                $pat.Invoke()
                Start-Sleep -Milliseconds 900
                return "uia-invoke"
            }
            # 2. coordinate click via PostMessage (client coords)
            $rect = $el.Current.BoundingRectangle
            if ($rect.Width -gt 0 -and $rect.Height -gt 0) {
                $cx = [int](($rect.Left + $rect.Right) / 2)
                $cy = [int](($rect.Top + $rect.Bottom) / 2)
                $pt = New-Object TMNat32+POINT
                $pt.X = $cx; $pt.Y = $cy
                [void][TMNat32]::ScreenToClient($hwnd, [ref]$pt)
                $lParam = [IntPtr](($pt.Y -shl 16) -bor ($pt.X -band 0xFFFF))
                [void][TMNat32]::PostMessage($hwnd, 0x0201, [IntPtr]1, $lParam)  # WM_LBUTTONDOWN
                Start-Sleep -Milliseconds 60
                [void][TMNat32]::PostMessage($hwnd, 0x0202, [IntPtr]0, $lParam)  # WM_LBUTTONUP
                Start-Sleep -Milliseconds 900
                return "postmessage-click"
            }
        }
    } catch { }
    return "not-found"
}

function Capture-Window([IntPtr]$hwnd, [string]$file) {
    $r = Get-WindowRect $hwnd
    $w = $r.Right - $r.Left
    $h = $r.Bottom - $r.Top
    if ($w -le 0 -or $h -le 0) { return $false }
    $bmp = New-Object System.Drawing.Bitmap $w, $h
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    try {
        $g.CopyFromScreen($r.Left, $r.Top, 0, 0, $bmp.Size)
        $bmp.Save($file, [System.Drawing.Imaging.ImageFormat]::Png)
    } finally {
        $g.Dispose()
        $bmp.Dispose()
    }
    return $true
}

# ---- launch ----
$ad = Join-Path $repo ("tmp\v105-" + $Instance + "-appdata")
if (-not (Test-Path (Join-Path $ad "TokenMonitor"))) { New-Item -ItemType Directory -Force -Path (Join-Path $ad "TokenMonitor") | Out-Null }
$cfg = [ordered]@{
    demo_mode = $false
    engine = [ordered]@{ type = "basalt"; base_url = $EngineUrl }
    collection = [ordered]@{ engine_interval_ms = 1000; hardware_interval_ms = 2000; slots_interval_ms = 1000; request_retention_days = 30; history_retention_days = 366 }
    network = [ordered]@{ lan_enabled = $false; port = $Port; bind_address = "127.0.0.1" }
    appearance = [ordered]@{ theme = "light" }
    desktop = [ordered]@{ close_to_tray = $true; start_minimized = $false }
}
[System.IO.File]::WriteAllText((Join-Path $ad "TokenMonitor\config.json"), ($cfg | ConvertTo-Json -Depth 6), (New-Object System.Text.UTF8Encoding($false)))
# stale listener cleanup: a previous (possibly broken-pipe-killed) run may
# still hold the port -> the new launch would pop the port-in-use MessageBox.
$staleLis = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
if ($staleLis) {
    Log ("killing stale listener on port {0} (pid {1})" -f $Port, $staleLis.OwningProcess)
    Stop-Process -Id ([int]$staleLis.OwningProcess) -Force -ErrorAction SilentlyContinue
    Start-Sleep -Milliseconds 1000
}
$env:TM_INSTANCE = $Instance
$env:APPDATA = $ad
Log ("launching native instance: port {0} appdata {1}" -f $Port, $ad)
$proc = Start-Process $Exe -PassThru -RedirectStandardOutput (Join-Path $ad "native.out") -RedirectStandardError (Join-Path $ad "native.err")
$healthy = $false
for ($w = 0; $w -lt 60; $w++) {
    Start-Sleep -Milliseconds 500
    try { $h = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $Port) -TimeoutSec 2; if ($h.status) { $healthy = $true; break } } catch { }
}
if (-not $healthy) { Log "ERROR: health never came up"; exit 1 }
Start-Sleep -Seconds 4  # window + WebView2 settle
$hwnd = Find-WailsWindow ([int]$proc.Id)
if ($hwnd -eq [IntPtr]::Zero) { Log "ERROR: wailsWindow not found"; Stop-Process -Id $proc.Id -Force; exit 1 }
$rect = Get-WindowRect $hwnd
Log ("window ready: hwnd={0} rect={1},{2}-{3},{4}" -f $hwnd, $rect.Left, $rect.Top, $rect.Right, $rect.Bottom)

$base = "http://127.0.0.1:$Port"
function Put-Settings($body) {
    try {
        Invoke-RestMethod -Method Put -Uri ($base + "/api/v1/settings") -ContentType "application/json" -Body ($body | ConvertTo-Json -Depth 5) -TimeoutSec 6 | Out-Null
    } catch { Log ("PUT settings failed: " + $_.Exception.Message) }
}

# UIA window element: match by NativeWindowHandle (ProcessId conditions miss
# windows when several TokenMonitor instances are alive; only VISIBLE windows
# appear in RootElement.Children - our window is visible by design).
$win = Find-UiaWindow $hwnd
if (-not $win) { Log "WARNING: UIA window element not found - nav clicks will report not-found" }
else {
    $dbgDesc = $win.FindAll([System.Windows.Automation.TreeScope]::Descendants, [System.Windows.Automation.Condition]::TrueCondition)
    $dbgHl = @($dbgDesc | Where-Object { [string]$_.Current.ControlType.ProgrammaticName -eq 'ControlType.Hyperlink' })
    Log ("UIA debug: win pid=" + $win.Current.ProcessId + " desc=" + @($dbgDesc).Count + " hyperlinks=" + $dbgHl.Count + " names=[" + (($dbgHl | ForEach-Object { [string]$_.Current.Name }) -join ',') + "]")
}

$manifest = [ordered]@{ generated_at = (Get-Date).ToString("s"); port = $Port; hwnd = [string]$hwnd; shots = @() }
$PAGES = @(
    @{ key = "overview"; name = "概览" },
    @{ key = "usage"; name = "用量" },
    @{ key = "system"; name = "系统" },
    @{ key = "settings"; name = "设置" }
)

# default-size shots: 4 pages x light/dark
$defaultW = $rect.Right - $rect.Left
$defaultH = $rect.Bottom - $rect.Top
foreach ($theme in @("light", "dark")) {
    Put-Settings @{ appearance = @{ theme = $theme } }
    Start-Sleep -Seconds 2
    foreach ($pg in $PAGES) {
        $method = Invoke-Nav $hwnd $win $pg.name
        Start-Sleep -Milliseconds 600
        $file = Join-Path $OutDir ("{0}-{1}-{2}-{3}x{4}.png" -f $Tag, $pg.key, $theme, $defaultW, $defaultH)
        $ok = Capture-Window $hwnd $file
        $manifest.shots += [ordered]@{ file = (Split-Path -Leaf $file); page = $pg.key; theme = $theme; size = "${defaultW}x${defaultH}"; nav = $method; captured = $ok }
        Log ("shot {0} nav={1} captured={2}" -f (Split-Path -Leaf $file), $method, $ok)
    }
}

# mobile-size shots: overview + settings, light
[void][TMNat32]::SetWindowPos($hwnd, [IntPtr]::Zero, 0, 0, 400, 860, 0x0002 -bor 0x0004 -bor 0x0010)
Start-Sleep -Seconds 2
foreach ($pgKey in @("overview", "settings")) {
    $pg = $PAGES | Where-Object { $_.key -eq $pgKey }
    $method = Invoke-Nav $hwnd $win $pg.name
    Start-Sleep -Milliseconds 600
    $file = Join-Path $OutDir ("{0}-{1}-light-400x860.png" -f $Tag, $pgKey)
    $ok = Capture-Window $hwnd $file
    $manifest.shots += [ordered]@{ file = (Split-Path -Leaf $file); page = $pgKey; theme = "light"; size = "400x860"; nav = $method; captured = $ok }
    Log ("shot {0} nav={1} captured={2}" -f (Split-Path -Leaf $file), $method, $ok)
}
# restore default size
[void][TMNat32]::SetWindowPos($hwnd, [IntPtr]::Zero, 0, 0, $defaultW, $defaultH, 0x0002 -bor 0x0004 -bor 0x0010)
Start-Sleep -Seconds 1

# offline state shot (engine unreachable)
if (-not $SkipOffline) {
    $origEngine = $EngineUrl
    Put-Settings @{ engine = @{ base_url = "http://127.0.0.1:9" } }
    $offOk = $false
    for ($w = 0; $w -lt 30; $w++) {
        Start-Sleep -Milliseconds 500
        try {
            $ov = Invoke-RestMethod -Uri ($base + "/api/v1/overview") -TimeoutSec 3
            if ($ov.engine -and $ov.engine.online -eq $false) { $offOk = $true; break }
        } catch { }
    }
    $method = Invoke-Nav $hwnd $win "概览"
    Start-Sleep -Seconds 2
    $file = Join-Path $OutDir ("{0}-overview-light-{1}x{2}-offline.png" -f $Tag, $defaultW, $defaultH)
    $ok = Capture-Window $hwnd $file
    $manifest.shots += [ordered]@{ file = (Split-Path -Leaf $file); page = "overview"; theme = "light"; size = "${defaultW}x${defaultH}"; nav = $method; captured = $ok; offlineObserved = $offOk }
    Log ("shot {0} offlineObserved={1}" -f (Split-Path -Leaf $file), $offOk)
    Put-Settings @{ engine = @{ base_url = $origEngine } }
    Start-Sleep -Seconds 2
}

($manifest | ConvertTo-Json -Depth 6) | Out-File (Join-Path $OutDir "manifest.json") -Encoding utf8
Log ("done: {0} shots; manifest: {1}" -f @($manifest.shots).Count, (Join-Path $OutDir "manifest.json"))
# stop instance
try {
    Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
} catch { }
exit 0
