# v105r3-native-capture.ps1 - native Wails window capture WITH VERIFICATION
# (Agent E, contract Sec.5). Replaces v105r2-native-window.ps1, which mislabeled
# shots: "native-overview-light-400x860.png" was actually 960x860 DARK because
#   (a) Wails MinWidth 960 (internal/app/app.go) clamps SetWindowPos(400) -
#       verified via WM_GETMINMAXINFO ptMinTrackSize=960x640 + measured rect;
#   (b) the script's light->dark theme loop ended on dark and the mobile/offline
#       sections never PUT light back - the async chain itself is fast
#       (PUT->settings_changed ~20ms, v105r3-native-probe evidence.json).
#
# This script verifies BEFORE/AFTER every capture and never labels silently:
#   - size:     GetWindowRect measured; filename uses the MEASURED size; a
#               clamped request is recorded (requested vs actual);
#   - theme:    explicit PUT per section + pixel classification of the captured
#               PNG (light avgLum>=140 / dark<=90, CDP unavailable for this
#               Wails build - go-webview2 clears WEBVIEW2_ADDITIONAL_BROWSER_-
#               ARGUMENTS); mismatch -> up to 3 attempts, then an error entry;
#   - loaded:   UIA nav must succeed + pixel variance >= 8 (blank page guard).
#
# 400px mobile acceptance is NOT this script's job: the native window cannot go
# below 960x640, so 960px shots are desktop-layout (>=768px breakpoint) evidence
# only; true 400px acceptance uses the browser-viewport matrix
# (scripts/v105r2-matrix.mjs, viewports 320..430).
#
# Shots (11): 4 pages x light/dark @ measured default size (1280x860),
#             overview+settings @ clamped 960x860 light (the "mobile attempt"),
#             overview offline @ default size light.
# Output: shots/v105r3-native/<tag>-*.png + manifest.json. Exit 0 = all shots
# verified, 1 = at least one unverified (see manifest). ASCII only.
param(
    [int]$Port = 9194,
    [string]$Instance = "v105r3nat",
    [string]$Exe = "",
    [string]$EngineUrl = "http://127.0.0.1:9091",
    [string]$OutDir = "",
    [string]$Tag = "native",
    [switch]$SkipOffline
)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }
# NOTE: build with -tags production (wails build does this automatically; a
# plain `go build` pops the "correct build tags" MessageBox and NEVER creates
# the wailsWindow). The e-suffixed path keeps Agent E's build out of the
# shared tmp\v105r3 directory another agent also writes to.
if ($Exe -eq "") { $Exe = Join-Path $repo "tmp\v105r3-e\TokenMonitor.exe" }
if ($OutDir -eq "") { $OutDir = Join-Path $repo "shots\v105r3-native" }
if (-not [System.IO.Path]::IsPathRooted($OutDir)) { $OutDir = Join-Path $repo $OutDir }
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Force -Path $OutDir | Out-Null }
if (-not (Test-Path $Exe)) { Write-Host "ERROR: exe not found $Exe"; exit 2 }
function Log([string]$m) { Write-Host ("[{0:HH:mm:ss}] {1}" -f (Get-Date), $m) }

Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public class TMR3Cap32 {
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

# Chinese UI literals built from code points so this file stays PURE ASCII:
# PS 5.1 reads BOM-less .ps1 as ANSI, and every edit-tool save strips the BOM,
# which mojibakes Chinese string literals and silently breaks UIA name matching
# (verified 2027-01-01: nav not-found on every shot while the page rendered
# fine). Code points make the encoding class of bug impossible.
$CN = @{
    overview    = [string]::Concat([char]0x6982, [char]0x89C8)  # GaiLan
    usage       = [string]::Concat([char]0x7528, [char]0x91CF)  # YongLiang
    system      = [string]::Concat([char]0x7CFB, [char]0x7EDF)  # XiTong
    settings    = [string]::Concat([char]0x8BBE, [char]0x7F6E)  # SheZhi
    refresh     = [string]::Concat([char]0x5237, [char]0x65B0)  # ShuaXin (error-page button)
    errHeadline = [string]::Concat([char]0x6B64, [char]0x9875, [char]0x5B58, [char]0x5728, [char]0x95EE, [char]0x9898) # CiYeCunZaiWenTi
}

function Find-WailsWindow([int]$expectPid) {
    $script:F = [IntPtr]::Zero
    $cb = [TMR3Cap32+EnumWindowsProc]{
        param($h, $l)
        $p = 0
        [void][TMR3Cap32]::GetWindowThreadProcessId($h, [ref]$p)
        if ($p -eq $expectPid -and [TMR3Cap32]::IsWindowVisible($h)) {
            $sb = New-Object System.Text.StringBuilder 256
            [void][TMR3Cap32]::GetClassName($h, $sb, 256)
            if ($sb.ToString() -eq 'wailsWindow') { $script:F = $h; return $false }
        }
        return $true
    }
    [void][TMR3Cap32]::EnumWindows($cb, [IntPtr]::Zero)
    return $script:F
}

function Get-WindowSize([IntPtr]$hwnd) {
    $r = New-Object TMR3Cap32+RECT
    [void][TMR3Cap32]::GetWindowRect($hwnd, [ref]$r)
    return [ordered]@{ w = ($r.Right - $r.Left); h = ($r.Bottom - $r.Top); left = $r.Left; top = $r.Top }
}

# UIA window element by NativeWindowHandle (ProcessId conditions miss windows
# when several TokenMonitor instances are alive; only VISIBLE windows appear in
# RootElement.Children - our window is visible by design).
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
# fallback PostMessage mouse click at client coords. WebView2 builds its
# accessibility tree LAZILY and PropertyCondition searches proved unreliable,
# so: enumerate descendants and filter in code, retrying while the tree builds.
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
                $pt = New-Object TMR3Cap32+POINT
                $pt.X = $cx; $pt.Y = $cy
                [void][TMR3Cap32]::ScreenToClient($hwnd, [ref]$pt)
                $lParam = [IntPtr](($pt.Y -shl 16) -bor ($pt.X -band 0xFFFF))
                [void][TMR3Cap32]::PostMessage($hwnd, 0x0201, [IntPtr]1, $lParam)  # WM_LBUTTONDOWN
                Start-Sleep -Milliseconds 60
                [void][TMR3Cap32]::PostMessage($hwnd, 0x0202, [IntPtr]0, $lParam)  # WM_LBUTTONUP
                Start-Sleep -Milliseconds 900
                return "postmessage-click"
            }
        }
    } catch { }
    return "not-found"
}

# WebView2 error-page recovery (R3 capture lesson): the renderer process can
# die at startup ("ERR | WebView2wProcess failed with kind 1" in the instance
# err log; page shows the "this page has a problem" headline / RESULT_CODE_KILLED
# and stays until reload). The error page is detected via UIA (the refresh
# Button or the headline text) and repaired by invoking that Button. Observed
# only on capture-shaped launches
# (resize+PUT seconds after window ready); other instances stayed healthy.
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
        Log ("  webview error page detected (renderer killed?) - invoking refresh (attempt {0})" -f ($i + 1))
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
                    $pt = New-Object TMR3Cap32+POINT
                    $pt.X = $cx; $pt.Y = $cy
                    [void][TMR3Cap32]::ScreenToClient($hwnd, [ref]$pt)
                    $lParam = [IntPtr](($pt.Y -shl 16) -bor ($pt.X -band 0xFFFF))
                    [void][TMR3Cap32]::PostMessage($hwnd, 0x0201, [IntPtr]1, $lParam)
                    Start-Sleep -Milliseconds 60
                    [void][TMR3Cap32]::PostMessage($hwnd, 0x0202, [IntPtr]0, $lParam)
                }
            }
        } catch { Log ("  refresh click failed: " + $_.Exception.Message) }
        Start-Sleep -Seconds 3
    }
    return $win
}

# Pixel classifier: 16x16 grid over the CONTENT area (skip top 40px of window
# chrome). avgLum >= 140 -> light, <= 90 -> dark, else mixed. variance (max-min
# luminance) doubles as a rendered-page guard (blank/unrendered page ~= 0).
function Get-PixelTheme([string]$file) {
    if (-not (Test-Path $file)) { return $null }
    $bmp = New-Object System.Drawing.Bitmap($file)
    try {
        $w = $bmp.Width; $h = $bmp.Height
        $top = 40; if ($top -ge $h) { $top = 0 }
        # 16x16 grid (256 points): a 6x6 grid false-negative'd sparse-but-
        # rendered pages (all samples on uniform background/empty chart ->
        # max-min ~ 7). 256 points always hit text/chart pixels on a rendered
        # page while a truly blank page stays ~0.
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
    $r = New-Object TMR3Cap32+RECT
    [void][TMR3Cap32]::GetWindowRect($hwnd, [ref]$r)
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

# ---- launch isolated instance ----
# Wipe the appdata first: a HALF-INITIALIZED WebView2 profile (e.g. left behind
# by a run that died at the build-tags MessageBox before creating the window)
# makes the accessibility tree stay empty (UIA nav not-found) and the rendered
# theme flap between captures - verified 2027-01-01: fresh appdata = clean
# 5/5 rounds (v105r3-native-diag), reused polluted appdata = 0/11 (v105r3nat).
$ad = Join-Path $repo ("tmp\v105-" + $Instance + "-appdata")
if (Test-Path $ad) {
    Log ("wiping stale appdata: {0}" -f $ad)
    Remove-Item -Recurse -Force -Path $ad -ErrorAction SilentlyContinue
    Start-Sleep -Milliseconds 500
}
New-Item -ItemType Directory -Force -Path (Join-Path $ad "TokenMonitor") | Out-Null
$cfg = [ordered]@{
    demo_mode = $false
    engine = [ordered]@{ type = "basalt"; base_url = $EngineUrl }
    collection = [ordered]@{ engine_interval_ms = 1000; hardware_interval_ms = 2000; slots_interval_ms = 1000; request_retention_days = 30; history_retention_days = 366 }
    network = [ordered]@{ lan_enabled = $false; port = $Port; bind_address = "127.0.0.1" }
    appearance = [ordered]@{ theme = "light" }
    desktop = [ordered]@{ close_to_tray = $true; start_minimized = $false }
}
[System.IO.File]::WriteAllText((Join-Path $ad "TokenMonitor\config.json"), ($cfg | ConvertTo-Json -Depth 6), (New-Object System.Text.UTF8Encoding($false)))
# stale listener cleanup: a previous run may still hold the port -> the new
# launch would pop the port-in-use MessageBox.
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
# Diagnostic: list #32770 dialogs belonging to our pid (a build-tags or
# port-in-use MessageBox blocks wailsWindow creation and is easy to miss).
function Log-DialogsForPid([int]$pid0) {
    try {
        $root = [System.Windows.Automation.AutomationElement]::RootElement
        $tops = $root.FindAll([System.Windows.Automation.TreeScope]::Children,
            [System.Windows.Automation.Condition]::TrueCondition)
        foreach ($t in $tops) {
            if ($t.Current.ProcessId -eq $pid0) {
                $hn = [int64]$t.Current.NativeWindowHandle
                $r = New-Object TMR3Cap32+RECT
                [void][TMR3Cap32]::GetWindowRect([IntPtr]$hn, [ref]$r)
                $w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
                if ($w -gt 600) { continue }  # main windows are larger; dialogs are small
                $texts = @()
                $desc = $t.FindAll([System.Windows.Automation.TreeScope]::Descendants,
                    [System.Windows.Automation.Condition]::TrueCondition)
                foreach ($d in $desc) {
                    $n = [string]$d.Current.Name
                    if ($n -and $n.Length -gt 3) { $texts += $n }
                }
                Log ("dialog pid={0} title=[{1}] text=[{2}]" -f $pid0, $t.Current.Name, (($texts | Select-Object -First 3) -join ' | '))
            }
        }
    } catch { Log ("dialog scan failed: " + $_.Exception.Message) }
}
# window discovery retry: a cold WebView2 profile can need >4s
$hwnd = [IntPtr]::Zero
$dialogReported = $false
for ($w = 0; $w -lt 20; $w++) {
    $hwnd = Find-WailsWindow ([int]$proc.Id)
    if ($hwnd -ne [IntPtr]::Zero) { break }
    if (-not $dialogReported -and $w -eq 5) { Log-DialogsForPid ([int]$proc.Id); $dialogReported = $true }
    Start-Sleep -Milliseconds 1000
}
if ($hwnd -eq [IntPtr]::Zero) {
    Log "ERROR: wailsWindow not found"
    Log-DialogsForPid ([int]$proc.Id)
    Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
    exit 1
}
# Longer settle: the WebView2 renderer needs a few seconds after window
# creation; resizing/PUTting immediately can coincide with the renderer's
# startup window (R3 capture lesson: first-shot error page).
Start-Sleep -Seconds 6
$win = Repair-WebView $hwnd $null
$defSize = Get-WindowSize $hwnd
$mgi = New-Object TMR3Cap32+MINMAXINFO
[void][TMR3Cap32]::SendMessage($hwnd, 0x0024, [IntPtr]::Zero, [ref]$mgi)
$minTrack = [ordered]@{ w = $mgi.ptMinTrackSize.X; h = $mgi.ptMinTrackSize.Y }
Log ("window ready: hwnd={0} rect={1}x{2} minTrackSize={3}x{4}" -f $hwnd, $defSize.w, $defSize.h, $minTrack.w, $minTrack.h)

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

$manifest = [ordered]@{
    generated_at = (Get-Date).ToString("s")
    port = $Port; hwnd = [string]$hwnd; exe = $Exe
    minTrackSize = $minTrack
    notes = @(
        "Native window minimum size is 960x640 (Wails MinWidth/MinHeight, internal/app/app.go:162-163; enforced by WM_GETMINMAXINFO ptMinTrackSize - verified live). SetWindowPos(400,860) is clamped to 960x860, so 960px shots are the native minimum-width representative, NOT 400px evidence.",
        "400px mobile acceptance uses the browser-viewport matrix (scripts/v105r2-matrix.mjs: viewports 320x568..430x932 are real below-768px layouts; the native 960px window still renders the desktop layout).",
        "Theme verified per shot by pixel classification of the captured PNG (avgLum>=140 light / <=90 dark; CDP unavailable: Wails v2.17.4 go-webview2 clears WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS). Page-load guard: pixel variance >= 8.",
        "Root cause of the R2 mislabels (shots/v105r2-native*): MinWidth clamp for the 400x860 filenames + the theme loop ending on dark with no reset before the mobile/offline sections. Evidence: shots/v105r3-native-probe/evidence.json."
    )
    shots = @()
}

# ---- verified shot routine ----
# $expectTheme: pixel-verified theme; $targetW/$targetH: measured window size
# the filename will claim. Returns a manifest entry; $script:ALL_OK tracks exit.
$script:ALL_OK = $true
function New-VerifiedShot {
    param([IntPtr]$hwnd, [System.Windows.Automation.AutomationElement]$win,
          [string]$pageKey, [string]$pageName, [string]$theme,
          [int]$targetW, [int]$targetH, [string]$requestedSize, [string]$suffix,
          [string]$clampFrom = "", [switch]$ExpectOffline, [bool]$offlineObserved = $false)
    $entry = [ordered]@{
        page = $pageKey; themeRequested = $theme; sizeRequested = $requestedSize
        nav = "not-attempted"; captured = $false; verified = $false; attempts = 0; error = ""
    }
    if ($clampFrom -ne "") {
        $entry.requestedClamp = [ordered]@{ requested = $clampFrom; clamped = ($requestedSize -ne $clampFrom) }
    }
    if ($ExpectOffline) { $entry.offlineObserved = $offlineObserved }
    $okSize = $false
    for ($attempt = 1; $attempt -le 3; $attempt++) {
        $entry.attempts = $attempt
        # 1) size: force the target rect, then MEASURE it (never trust the request)
        [void][TMR3Cap32]::SetWindowPos($hwnd, [IntPtr]::Zero, 0, 0, $targetW, $targetH, 0x0002 -bor 0x0004 -bor 0x0010)
        Start-Sleep -Milliseconds 1200
        $size = Get-WindowSize $hwnd
        $actualSize = "{0}x{1}" -f $size.w, $size.h
        $entry.sizeActual = $actualSize
        if ($size.w -ne $targetW -or $size.h -ne $targetH) {
            $entry.error = "size mismatch: want ${targetW}x${targetH}, got $actualSize"
            Log ("  shot {0}/{1} attempt {2}: {3}" -f $pageKey, $theme, $attempt, $entry.error)
            continue
        }
        $okSize = $true
        # 2) theme: PUT + settle (server-side; client-side verified by pixels below)
        Put-Settings @{ appearance = @{ theme = $theme } }
        Start-Sleep -Seconds 2
        # 3) navigate + 4) capture. Re-resolve the UIA window element EVERY
        # attempt: a stale/empty handle from startup would pin nav to
        # not-found for the whole run (R3 capture lesson). Repair a dead
        # renderer (error page) before navigating.
        Log ("  [dbg] {0}/{1} a{2}: resolve-ui" -f $pageKey, $theme, $attempt)
        $winNow = Find-UiaWindow $hwnd
        if ($winNow) { $win = $winNow }
        Log ("  [dbg] {0}/{1} a{2}: repair" -f $pageKey, $theme, $attempt)
        $win = Repair-WebView $hwnd $win
        Log ("  [dbg] {0}/{1} a{2}: invoke-nav" -f $pageKey, $theme, $attempt)
        $method = Invoke-Nav $hwnd $win $pageName
        Log ("  [dbg] {0}/{1} a{2}: nav={3}" -f $pageKey, $theme, $attempt, $method)
        $entry.nav = $method
        if ($method -eq "not-found" -and $win) {
            try {
                $dc = @($win.FindAll([System.Windows.Automation.TreeScope]::Descendants, [System.Windows.Automation.Condition]::TrueCondition)).Count
                $entry.uiaDescendants = $dc
            } catch { }
        }
        Start-Sleep -Milliseconds 600
        if ($ExpectOffline) { Start-Sleep -Seconds 2 }
        $file = Join-Path $OutDir ("{0}-{1}-{2}-{3}{4}.png" -f $Tag, $pageKey, $theme, $actualSize, $suffix)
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

# ---- section 1+2: default size, 4 pages x light/dark ----
foreach ($theme in @("light", "dark")) {
    Log ("=== default-size section: theme={0} size={1}x{2} ===" -f $theme, $defSize.w, $defSize.h)
    foreach ($pg in $PAGES) {
        $e = New-VerifiedShot -hwnd $hwnd -win $win -pageKey $pg.key -pageName $pg.name -theme $theme -targetW $defSize.w -targetH $defSize.h -requestedSize ("{0}x{1}" -f $defSize.w, $defSize.h) -suffix ""
    }
}

# ---- section 3: mobile attempt - request 400x860, measure the clamp ----
Log "=== mobile-attempt section: SetWindowPos 400x860 (clamped by MinWidth) ==="
[void][TMR3Cap32]::SetWindowPos($hwnd, [IntPtr]::Zero, 0, 0, 400, 860, 0x0002 -bor 0x0004 -bor 0x0010)
Start-Sleep -Milliseconds 1500
$clamped = Get-WindowSize $hwnd
$clampedSize = "{0}x{1}" -f $clamped.w, $clamped.h
Log ("requested 400x860 -> measured {0}" -f $clampedSize)
foreach ($pgKey in @("overview", "settings")) {
    $pg = $PAGES | Where-Object { $_.key -eq $pgKey }
    New-VerifiedShot -hwnd $hwnd -win $win -pageKey $pg.key -pageName $pg.name -theme "light" -targetW $clamped.w -targetH $clamped.h -requestedSize $clampedSize -clampFrom "400x860" -suffix "" | Out-Null
}
# restore default size
[void][TMR3Cap32]::SetWindowPos($hwnd, [IntPtr]::Zero, 0, 0, $defSize.w, $defSize.h, 0x0002 -bor 0x0004 -bor 0x0010)
Start-Sleep -Milliseconds 1000

# ---- section 4: offline state (engine unreachable), explicit light ----
if (-not $SkipOffline) {
    Log "=== offline section: engine base_url -> dead port, theme forced light ==="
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
    if (-not $offOk) { Log "WARNING: engine offline state never observed (shot still taken)" }
    New-VerifiedShot -hwnd $hwnd -win $win -pageKey "overview" -pageName $CN.overview -theme "light" -targetW $defSize.w -targetH $defSize.h -requestedSize ("{0}x{1}" -f $defSize.w, $defSize.h) -suffix "-offline" -ExpectOffline -offlineObserved $offOk | Out-Null
    Put-Settings @{ engine = @{ base_url = $origEngine } }
    Start-Sleep -Seconds 2
}

($manifest | ConvertTo-Json -Depth 8) | Out-File (Join-Path $OutDir "manifest.json") -Encoding utf8
$verifiedCount = @($manifest.shots | Where-Object { $_.verified }).Count
$totalCount = @($manifest.shots).Count
Log ("done: {0}/{1} shots verified; manifest: {2}" -f $verifiedCount, $totalCount, (Join-Path $OutDir "manifest.json"))
try { Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue } catch { }
if ($script:ALL_OK) { exit 0 } else { exit 1 }
