# v106-ui-native.ps1 - native Wails window capture @960x860, 4 pages x light/dark.
# (Agent E, v1.0.6 UI acceptance supplement; adapted from v105r3-native-capture.ps1.)
#
# Differences vs v105r3:
#   - single size section: SetWindowPos(960,860) and MEASURE before every shot
#     (filename claims the measured rect; a mismatch retries, then errors);
#   - 4 pages x light/dark = 8 shots, no offline / no 400px-clamp sections;
#   - optional -SeedDb copies a pre-populated monitor.db(+wal/shm) into the
#     isolated appdata so shots carry real usage data instead of empty state;
#   - output: shots/v106-ui/native960/<tag>-<page>-960x860-<theme>.png + manifest.
#
# Verification per shot (same discipline as v105r3, never labels silently):
#   - size:   GetWindowRect measured == 960x860 (Wails MinWidth is 960, so this
#             is the native minimum-width desktop-layout evidence);
#   - theme:  explicit PUT per shot + pixel classification of the PNG
#             (avgLum>=140 light / <=90 dark); mismatch -> up to 3 attempts;
#   - loaded: UIA nav must succeed + pixel variance >= 8 (blank-page guard).
#
# Usage:  pwsh -File scripts/v106-ui-native.ps1 [-Port 9415] [-SeedDb <db>]
# Exit 0 = all shots verified; 1 = at least one unverified (see manifest).
# Pure ASCII on purpose: PS 5.1 reads BOM-less .ps1 as ANSI; Chinese UI literals
# are built from code points (verified lesson from v105r3).
param(
    [int]$Port = 9415,
    [string]$Instance = "v106uin",
    [string]$Exe = "",
    [string]$EngineUrl = "http://127.0.0.1:9091",
    [string]$OutDir = "",
    [string]$Tag = "v106ui-native",
    [string]$SeedDb = ""
)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }
if ($Exe -eq "") { $Exe = Join-Path $repo "tmp\v106e\TokenMonitorV106UI.exe" }
if ($OutDir -eq "") { $OutDir = Join-Path $repo "shots\v106-ui\native960" }
if (-not [System.IO.Path]::IsPathRooted($OutDir)) { $OutDir = Join-Path $repo $OutDir }
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Force -Path $OutDir | Out-Null }
if (-not (Test-Path $Exe)) { Write-Host "ERROR: exe not found $Exe"; exit 2 }
function Log([string]$m) { Write-Host ("[{0:HH:mm:ss}] {1}" -f (Get-Date), $m) }

Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public class TMR6UICap {
  [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr hWnd, out RECT rect);
  [DllImport("user32.dll")] public static extern bool SetWindowPos(IntPtr hWnd, IntPtr after, int x, int y, int cx, int cy, uint flags);
  [DllImport("user32.dll")] public static extern IntPtr SendMessage(IntPtr hWnd, uint msg, IntPtr wParam, ref MINMAXINFO lparam);
  [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr hWnd, uint msg, IntPtr wParam, IntPtr lParam);
  [DllImport("user32.dll")] public static extern bool ScreenToClient(IntPtr hWnd, ref POINT p);
  [DllImport("user32.dll")] public static extern int GetClassName(IntPtr hWnd, System.Text.StringBuilder buf, int max);
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint pid);
  [DllImport("user32.dll")] public static extern bool EnumWindows(EnumWindowsProc cb, IntPtr lParam);
  [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr hWnd);
  public delegate bool EnumWindowsProc(IntPtr hWnd, IntPtr lParam);
  [StructLayout(LayoutKind.Sequential)] public struct RECT { public int Left, Top, Right, Bottom; }
  [StructLayout(LayoutKind.Sequential)] public struct POINT { public int X, Y; }
  [StructLayout(LayoutKind.Sequential)] public struct MINMAXINFO {
    public POINT ptReserved; public POINT ptMaxSize; public POINT ptMaxPosition;
    public POINT ptMinTrackSize; public POINT ptMaxTrackSize;
  }
}
"@
Add-Type -AssemblyName UIAutomationClient
Add-Type -AssemblyName UIAutomationTypes
Add-Type -AssemblyName System.Drawing

# Chinese UI literals from code points (pure-ASCII file discipline, v105r3 lesson).
$CN = @{
    overview    = [string]::Concat([char]0x6982, [char]0x89C8)  # GaiLan
    usage       = [string]::Concat([char]0x7528, [char]0x91CF)  # YongLiang
    system      = [string]::Concat([char]0x7CFB, [char]0x7EDF)  # XiTong
    settings    = [string]::Concat([char]0x8BBE, [char]0x7F6E)  # SheZhi
    refresh     = [string]::Concat([char]0x5237, [char]0x65B0)  # ShuaXin
    errHeadline = [string]::Concat([char]0x6B64, [char]0x9875, [char]0x5B58, [char]0x5728, [char]0x95EE, [char]0x9898)
}

function Find-WailsWindow([int]$expectPid) {
    $script:F = [IntPtr]::Zero
    $cb = [TMR6UICap+EnumWindowsProc]{
        param($h, $l)
        $p = 0
        [void][TMR6UICap]::GetWindowThreadProcessId($h, [ref]$p)
        if ($p -eq $expectPid -and [TMR6UICap]::IsWindowVisible($h)) {
            $sb = New-Object System.Text.StringBuilder 256
            [void][TMR6UICap]::GetClassName($h, $sb, 256)
            if ($sb.ToString() -eq 'wailsWindow') { $script:F = $h; return $false }
        }
        return $true
    }
    [void][TMR6UICap]::EnumWindows($cb, [IntPtr]::Zero)
    return $script:F
}

function Get-WindowSize([IntPtr]$hwnd) {
    $r = New-Object TMR6UICap+RECT
    [void][TMR6UICap]::GetWindowRect($hwnd, [ref]$r)
    return [ordered]@{ w = ($r.Right - $r.Left); h = ($r.Bottom - $r.Top) }
}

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

function Invoke-Nav([IntPtr]$hwnd, [System.Windows.Automation.AutomationElement]$win, [string]$pageName) {
    try {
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
            $rect = $el.Current.BoundingRectangle
            if ($rect.Width -gt 0 -and $rect.Height -gt 0) {
                $cx = [int](($rect.Left + $rect.Right) / 2)
                $cy = [int](($rect.Top + $rect.Bottom) / 2)
                $pt = New-Object TMR6UICap+POINT
                $pt.X = $cx; $pt.Y = $cy
                [void][TMR6UICap]::ScreenToClient($hwnd, [ref]$pt)
                $lParam = [IntPtr](($pt.Y -shl 16) -bor ($pt.X -band 0xFFFF))
                [void][TMR6UICap]::PostMessage($hwnd, 0x0201, [IntPtr]1, $lParam)
                Start-Sleep -Milliseconds 60
                [void][TMR6UICap]::PostMessage($hwnd, 0x0202, [IntPtr]0, $lParam)
                Start-Sleep -Milliseconds 900
                return "postmessage-click"
            }
        }
    } catch { }
    return "not-found"
}

function Test-WebViewErrorPage([System.Windows.Automation.AutomationElement]$win) {
    if (-not $win) { return $false }
    try {
        $desc = $win.FindAll([System.Windows.Automation.TreeScope]::Descendants,
            [System.Windows.Automation.Condition]::TrueCondition)
        foreach ($d in $desc) {
            $n = [string]$d.Current.Name
            if ($n -eq $CN.refresh -and
                [string]$d.Current.ControlType.ProgrammaticName -eq 'ControlType.Button') { return $true }
        }
        foreach ($d in $desc) {
            $n = [string]$d.Current.Name
            if ($n -match ([regex]::Escape($CN.errHeadline) + "|RESULT_CODE_KILLED")) { return $true }
        }
    } catch { }
    return $false
}

function Repair-WebView([IntPtr]$hwnd, [System.Windows.Automation.AutomationElement]$win) {
    for ($i = 0; $i -lt 3; $i++) {
        $w = Find-UiaWindow $hwnd
        if ($w) { $win = $w }
        if (-not (Test-WebViewErrorPage $win)) { return $win }
        Log ("  webview error page detected - invoking refresh (attempt {0})" -f ($i + 1))
        try {
            $desc = $win.FindAll([System.Windows.Automation.TreeScope]::Descendants,
                [System.Windows.Automation.Condition]::TrueCondition)
            $btn = $null
            foreach ($d in $desc) {
                if ([string]$d.Current.Name -eq $CN.refresh -and
                    [string]$d.Current.ControlType.ProgrammaticName -eq 'ControlType.Button') { $btn = $d; break }
            }
            if ($btn) {
                $pat = $null
                if ($btn.TryGetCurrentPattern([System.Windows.Automation.InvokePattern]::Pattern, [ref]$pat)) {
                    $pat.Invoke()
                } else {
                    $rect = $btn.Current.BoundingRectangle
                    $cx = [int](($rect.Left + $rect.Right) / 2)
                    $cy = [int](($rect.Top + $rect.Bottom) / 2)
                    $pt = New-Object TMR6UICap+POINT
                    $pt.X = $cx; $pt.Y = $cy
                    [void][TMR6UICap]::ScreenToClient($hwnd, [ref]$pt)
                    $lParam = [IntPtr](($pt.Y -shl 16) -bor ($pt.X -band 0xFFFF))
                    [void][TMR6UICap]::PostMessage($hwnd, 0x0201, [IntPtr]1, $lParam)
                    Start-Sleep -Milliseconds 60
                    [void][TMR6UICap]::PostMessage($hwnd, 0x0202, [IntPtr]0, $lParam)
                }
            }
        } catch { Log ("  refresh click failed: " + $_.Exception.Message) }
        Start-Sleep -Seconds 3
    }
    return $win
}

# 16x16 luminance grid over the content area (skip 40px of window chrome):
# avgLum>=140 light / <=90 dark / else mixed; variance doubles as blank guard.
function Get-PixelTheme([string]$file) {
    if (-not (Test-Path $file)) { return $null }
    $bmp = New-Object System.Drawing.Bitmap($file)
    try {
        $w = $bmp.Width; $h = $bmp.Height
        $top = 40; if ($top -ge $h) { $top = 0 }
        $sum = 0.0; $n = 0; $minL = 255.0; $maxL = 0.0
        for ($iy = 0; $iy -lt 16; $iy++) {
            for ($ix = 0; $ix -lt 16; $ix++) {
                $x = 10 + [int](($w - 20) * ($ix + 0.5) / 16)
                $y = $top + [int](($h - $top - 20) * ($iy + 0.5) / 16)
                if ($x -lt 0 -or $x -ge $w -or $y -lt $top -or $y -ge $h) { continue }
                $c = $bmp.GetPixel($x, $y)
                $l = 0.299 * $c.R + 0.587 * $c.G + 0.114 * $c.B
                $sum += $l; $n++
                if ($l -lt $minL) { $minL = $l }
                if ($l -gt $maxL) { $maxL = $l }
            }
        }
        if ($n -eq 0) { return $null }
        $avg = $sum / $n
        $theme = 'mixed'
        if ($avg -ge 140) { $theme = 'light' } elseif ($avg -le 90) { $theme = 'dark' }
        return [ordered]@{ avgLum = [Math]::Round($avg, 1); variance = [Math]::Round($maxL - $minL, 1); theme = $theme; width = $w; height = $h }
    } finally { $bmp.Dispose() }
}

function Capture-Window([IntPtr]$hwnd, [string]$file) {
    $r = New-Object TMR6UICap+RECT
    [void][TMR6UICap]::GetWindowRect($hwnd, [ref]$r)
    $w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
    if ($w -le 0 -or $h -le 0) { return $false }
    $bmp = New-Object System.Drawing.Bitmap $w, $h
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    try {
        $g.CopyFromScreen($r.Left, $r.Top, 0, 0, $bmp.Size)
        $bmp.Save($file, [System.Drawing.Imaging.ImageFormat]::Png)
    } finally { $g.Dispose(); $bmp.Dispose() }
    return $true
}

# ---- isolated instance (fresh appdata: polluted profile breaks UIA, v105r3 lesson)
$ad = Join-Path $repo ("tmp\" + $Instance + "-appdata")
if (Test-Path $ad) {
    Log ("wiping stale appdata: {0}" -f $ad)
    Remove-Item -Recurse -Force -Path $ad -ErrorAction SilentlyContinue
    Start-Sleep -Milliseconds 500
}
New-Item -ItemType Directory -Force -Path (Join-Path $ad "TokenMonitor") | Out-Null
if ($SeedDb -ne "") {
    if (-not (Test-Path $SeedDb)) { Write-Host "ERROR: SeedDb not found $SeedDb"; exit 2 }
    foreach ($ext in @("", "-wal", "-shm")) {
        $src = $SeedDb + $ext
        if (Test-Path $src) {
            Copy-Item $src (Join-Path $ad ("TokenMonitor\monitor.db" + $ext)) -Force
            Log ("seeded db file: monitor.db{0}" -f $ext)
        }
    }
}
$cfg = [ordered]@{
    demo_mode = $false
    engine = [ordered]@{ type = "basalt"; base_url = $EngineUrl }
    collection = [ordered]@{ engine_interval_ms = 1000; hardware_interval_ms = 2000; slots_interval_ms = 1000; request_retention_days = 30; history_retention_days = 366 }
    network = [ordered]@{ lan_enabled = $false; port = $Port; bind_address = "127.0.0.1" }
    appearance = [ordered]@{ theme = "light" }
    desktop = [ordered]@{ close_to_tray = $true; start_minimized = $false }
}
[System.IO.File]::WriteAllText((Join-Path $ad "TokenMonitor\config.json"), ($cfg | ConvertTo-Json -Depth 6), (New-Object System.Text.UTF8Encoding($false)))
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
if (-not $healthy) { Log "ERROR: health never came up"; Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue; exit 1 }
Start-Sleep -Seconds 3
$hwnd = [IntPtr]::Zero
for ($w = 0; $w -lt 20; $w++) {
    $hwnd = Find-WailsWindow ([int]$proc.Id)
    if ($hwnd -ne [IntPtr]::Zero) { break }
    Start-Sleep -Milliseconds 1000
}
if ($hwnd -eq [IntPtr]::Zero) {
    Log "ERROR: wailsWindow not found"
    Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
    exit 1
}
Start-Sleep -Seconds 6
$win = Repair-WebView $hwnd $null
$mgi = New-Object TMR6UICap+MINMAXINFO
[void][TMR6UICap]::SendMessage($hwnd, 0x0024, [IntPtr]::Zero, [ref]$mgi)
Log ("window ready: hwnd={0} minTrackSize={1}x{2}" -f $hwnd, $mgi.ptMinTrackSize.X, $mgi.ptMinTrackSize.Y)

$base = "http://127.0.0.1:$Port"
function Put-Settings($body) {
    try {
        Invoke-RestMethod -Method Put -Uri ($base + "/api/v1/settings") -ContentType "application/json" -Body ($body | ConvertTo-Json -Depth 5) -TimeoutSec 6 | Out-Null
    } catch { Log ("PUT settings failed: " + $_.Exception.Message) }
}

$win = Find-UiaWindow $hwnd
if (-not $win) { Log "WARNING: UIA window element not found - nav clicks will report not-found" }

$PAGES = @(
    @{ key = "overview"; name = $CN.overview },
    @{ key = "usage"; name = $CN.usage },
    @{ key = "system"; name = $CN.system },
    @{ key = "settings"; name = $CN.settings }
)

$TARGET_W = 960
$TARGET_H = 860
$manifest = [ordered]@{
    generated_at = (Get-Date).ToString("s")
    port = $Port; hwnd = [string]$hwnd; exe = $Exe; seedDb = $SeedDb
    minTrackSize = [ordered]@{ w = $mgi.ptMinTrackSize.X; h = $mgi.ptMinTrackSize.Y }
    notes = @(
        "Native window is clamped at 960x640 minimum (Wails MinWidth/MinHeight, WM_GETMINMAXINFO verified); 960x860 is the native minimum-width desktop-layout (>=768px breakpoint) evidence, not a mobile layout.",
        "Theme verified per shot by pixel classification of the captured PNG (avgLum>=140 light / <=90 dark; CDP unavailable for this Wails build). Page-load guard: pixel variance >= 8.",
        "Size verified per shot by GetWindowRect measurement after SetWindowPos(960,860); filename claims the measured rect."
    )
    shots = @()
}

$script:ALL_OK = $true
function New-VerifiedShot {
    param([IntPtr]$hwnd, [System.Windows.Automation.AutomationElement]$win,
          [string]$pageKey, [string]$pageName, [string]$theme)
    $entry = [ordered]@{
        page = $pageKey; themeRequested = $theme; sizeRequested = "${TARGET_W}x${TARGET_H}"
        nav = "not-attempted"; captured = $false; verified = $false; attempts = 0; error = ""
    }
    for ($attempt = 1; $attempt -le 3; $attempt++) {
        $entry.attempts = $attempt
        # 1) size: force 960x860, then MEASURE (never trust the request)
        [void][TMR6UICap]::SetWindowPos($hwnd, [IntPtr]::Zero, 0, 0, $TARGET_W, $TARGET_H, 0x0002 -bor 0x0004 -bor 0x0010)
        Start-Sleep -Milliseconds 1200
        $size = Get-WindowSize $hwnd
        $actualSize = "{0}x{1}" -f $size.w, $size.h
        $entry.sizeActual = $actualSize
        if ($size.w -ne $TARGET_W -or $size.h -ne $TARGET_H) {
            $entry.error = "size mismatch: want ${TARGET_W}x${TARGET_H}, got $actualSize"
            Log ("  shot {0}/{1} attempt {2}: {3}" -f $pageKey, $theme, $attempt, $entry.error)
            continue
        }
        # 2) theme: PUT + settle (client-side verified by pixels below)
        Put-Settings @{ appearance = @{ theme = $theme } }
        Start-Sleep -Seconds 2
        # 3) navigate + 4) capture; re-resolve UIA element every attempt (v105r3 lesson)
        $winNow = Find-UiaWindow $hwnd
        if ($winNow) { $win = $winNow }
        $win = Repair-WebView $hwnd $win
        $method = Invoke-Nav $hwnd $win $pageName
        $entry.nav = $method
        Start-Sleep -Milliseconds 600
        $file = Join-Path $OutDir ("{0}-{1}-{2}-{3}.png" -f $Tag, $pageKey, $theme, $actualSize)
        $entry.file = Split-Path -Leaf $file
        $ok = Capture-Window $hwnd $file
        $entry.captured = $ok
        if (-not $ok) { $entry.error = "capture failed"; continue }
        # 5) verify pixels: theme + rendered content
        $pt = Get-PixelTheme $file
        if (-not $pt) { $entry.error = "pixel analysis failed"; continue }
        $entry.avgLum = $pt.avgLum; $entry.variance = $pt.variance; $entry.themeVerified = $pt.theme
        if ($pt.theme -ne $theme) {
            $entry.error = "theme mismatch: requested $theme, pixels say $($pt.theme) (avgLum=$($pt.avgLum))"
            Log ("  shot {0}/{1} attempt {2}: {3}" -f $pageKey, $theme, $attempt, $entry.error)
            continue
        }
        if ($pt.variance -lt 8) {
            $entry.error = "page looks blank/unrendered (variance=$($pt.variance))"
            Log ("  shot {0}/{1} attempt {2}: {3}" -f $pageKey, $theme, $attempt, $entry.error)
            continue
        }
        if ($method -eq "not-found") {
            $entry.error = "nav not-found (page load unverified)"
            continue
        }
        $entry.verified = $true
        $entry.error = ""
        break
    }
    $manifest.shots += $entry
    if (-not $entry.verified) { $script:ALL_OK = $false }
    Log ("shot {0} nav={1} verified={2} attempts={3} {4}" -f $entry.file, $entry.nav, $entry.verified, $entry.attempts, $entry.error)
    return $entry
}

Log "=== 960x860 section: 4 pages x light/dark ==="
foreach ($theme in @("light", "dark")) {
    foreach ($pg in $PAGES) {
        New-VerifiedShot -hwnd $hwnd -win $win -pageKey $pg.key -pageName $pg.name -theme $theme | Out-Null
    }
}

($manifest | ConvertTo-Json -Depth 8) | Out-File (Join-Path $OutDir "manifest.json") -Encoding utf8
$verifiedCount = @($manifest.shots | Where-Object { $_.verified }).Count
$totalCount = @($manifest.shots).Count
Log ("done: {0}/{1} shots verified; manifest: {2}" -f $verifiedCount, $totalCount, (Join-Path $OutDir "manifest.json"))
try { Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue } catch { }
if ($script:ALL_OK) { exit 0 } else { exit 1 }