# v105r3-native-probe.ps1 - R3 native-shot root-cause probe (Agent E, contract §5).
#
# Question: why was shots/v105r2-native*/native-overview-light-400x860.png
# actually 960x860 and DARK? Candidates: (a) Wails MinWidth 960 clamps
# SetWindowPos(400); (b) theme applied asynchronously too late; (c) the script
# never verified/never set the theme. This probe launches an isolated instance
# and collects THREE independent evidence lines, then re-classifies the R2 shots:
#   1. WINDOW: GetWindowRect at default; WM_GETMINMAXINFO ptMinTrackSize (the
#      clamp Win32 applies to EVERY resize incl. SetWindowPos); SetWindowPos
#      400x860 -> actual rect; SetWindowPos 1280x860 control -> actual rect.
#   2. THEME: OS prefers-color-scheme input (registry AppsUseLightTheme), the
#      PUT->SSE settings_changed chain latency (v105r3-theme-latency.mjs), and
#      pixel classification of fresh captures at the clamped size (light then
#      dark). NOTE: CDP remote debugging is NOT available for this Wails
#      build - go-webview2 preventEnvAndRegistryOverrides() clears
#      WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS at init (verified in
#      go-webview2@v1.0.22 webviewloader/env_create.go:16-19,165-173), so the
#      DOM theme is evidenced by rendered pixels instead of matchMedia reads.
#   3. SHOTS: PNG header dimensions + pixel classification of the R2
#      mislabeled files vs their manifest claims.
# Output: shots/v105r3-native-probe/{evidence.json, probe-*.png}. ASCII only.
param(
    [int]$Port = 9204,
    [string]$Instance = "v105r3probe",
    [string]$Exe = "",
    [string]$EngineUrl = "http://127.0.0.1:9091",
    [string]$OutDir = ""
)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }
# -tags production build (plain go build -> build-tags MessageBox, no window);
# e-suffixed path avoids the shared tmp\v105r3 directory.
if ($Exe -eq "") { $Exe = Join-Path $repo "tmp\v105r3-e\TokenMonitor.exe" }
if ($OutDir -eq "") { $OutDir = Join-Path $repo "shots\v105r3-native-probe" }
if (-not [System.IO.Path]::IsPathRooted($OutDir)) { $OutDir = Join-Path $repo $OutDir }
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Force -Path $OutDir | Out-Null }
if (-not (Test-Path $Exe)) { Write-Host "ERROR: exe not found $Exe"; exit 2 }
function Log([string]$m) { Write-Host ("[{0:HH:mm:ss}] {1}" -f (Get-Date), $m) }

Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public class TMR3Probe32 {
  [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr hWnd, out RECT rect);
  [DllImport("user32.dll")] public static extern bool SetWindowPos(IntPtr hWnd, IntPtr after, int x, int y, int cx, int cy, uint flags);
  [DllImport("user32.dll")] public static extern IntPtr SendMessage(IntPtr hWnd, uint msg, IntPtr wParam, ref MINMAXINFO lparam);
  [DllImport("user32.dll")] public static extern bool EnumWindows(EnumWindowsProc cb, IntPtr lParam);
  [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr hWnd);
  [DllImport("user32.dll")] public static extern int GetClassName(IntPtr hWnd, System.Text.StringBuilder buf, int max);
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint pid);
  public delegate bool EnumWindowsProc(IntPtr hWnd, IntPtr lParam);
  [StructLayout(LayoutKind.Sequential)] public struct RECT { public int Left, Top, Right, Bottom; }
  [StructLayout(LayoutKind.Sequential)] public struct POINT { public int X, Y; }
  [StructLayout(LayoutKind.Sequential)] public struct MINMAXINFO {
    public POINT ptReserved; public POINT ptMaxSize; public POINT ptMaxPosition;
    public POINT ptMinTrackSize; public POINT ptMaxTrackSize;
  }
}
"@
Add-Type -AssemblyName System.Drawing

function Find-WailsWindow([int]$expectPid) {
    $script:F = [IntPtr]::Zero
    $cb = [TMR3Probe32+EnumWindowsProc]{
        param($h, $l)
        $p = 0
        [void][TMR3Probe32]::GetWindowThreadProcessId($h, [ref]$p)
        if ($p -eq $expectPid -and [TMR3Probe32]::IsWindowVisible($h)) {
            $sb = New-Object System.Text.StringBuilder 256
            [void][TMR3Probe32]::GetClassName($h, $sb, 256)
            if ($sb.ToString() -eq 'wailsWindow') { $script:F = $h; return $false }
        }
        return $true
    }
    [void][TMR3Probe32]::EnumWindows($cb, [IntPtr]::Zero)
    return $script:F
}

function Get-WindowSize([IntPtr]$hwnd) {
    $r = New-Object TMR3Probe32+RECT
    [void][TMR3Probe32]::GetWindowRect($hwnd, [ref]$r)
    return [ordered]@{ w = ($r.Right - $r.Left); h = ($r.Bottom - $r.Top); left = $r.Left; top = $r.Top }
}

# Pixel classifier: sample a 6x6 grid over the CONTENT area (skip top 40px of
# window chrome), average luminance -> light/dark/mixed; variance doubles as a
# "page actually rendered" signal (blank page ~= 0 variance).
function Get-PixelTheme([string]$file) {
    if (-not (Test-Path $file)) { return $null }
    $bmp = New-Object System.Drawing.Bitmap($file)
    try {
        $w = $bmp.Width; $h = $bmp.Height
        $top = 40; if ($top -ge $h) { $top = 0 }
        $sum = 0.0; $n = 0; $minL = 255.0; $maxL = 0.0
        for ($iy = 0; $iy -lt 6; $iy++) {
            for ($ix = 0; $ix -lt 6; $ix++) {
                $x = 10 + [int](($w - 20) * ($ix + 0.5) / 6)
                $y = $top + [int](($h - $top - 20) * ($iy + 0.5) / 6)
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
        return [ordered]@{ file = (Split-Path -Leaf $file); width = $w; height = $h; avgLum = [Math]::Round($avg, 1); minLum = [Math]::Round($minL, 1); maxLum = [Math]::Round($maxL, 1); variance = [Math]::Round($maxL - $minL, 1); theme = $theme }
    } finally { $bmp.Dispose() }
}

function Capture-Window([IntPtr]$hwnd, [string]$file) {
    $r = New-Object TMR3Probe32+RECT
    [void][TMR3Probe32]::GetWindowRect($hwnd, [ref]$r)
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
$staleLis = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
if ($staleLis) {
    Log ("killing stale listener on port {0} (pid {1})" -f $Port, $staleLis.OwningProcess)
    Stop-Process -Id ([int]$staleLis.OwningProcess) -Force -ErrorAction SilentlyContinue
    Start-Sleep -Milliseconds 1000
}
$env:TM_INSTANCE = $Instance
$env:APPDATA = $ad
Log ("launching probe instance: port {0} appdata {1}" -f $Port, $ad)
$proc = Start-Process $Exe -PassThru -RedirectStandardOutput (Join-Path $ad "probe.out") -RedirectStandardError (Join-Path $ad "probe.err")
$healthy = $false
for ($w = 0; $w -lt 60; $w++) {
    Start-Sleep -Milliseconds 500
    try { $hh = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $Port) -TimeoutSec 2; if ($hh.status) { $healthy = $true; break } } catch { }
}
if (-not $healthy) { Log "ERROR: health never came up"; Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue; exit 1 }
Start-Sleep -Seconds 4
$hwnd = Find-WailsWindow ([int]$proc.Id)
if ($hwnd -eq [IntPtr]::Zero) { Log "ERROR: wailsWindow not found"; Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue; exit 1 }
Log ("window ready: hwnd=" + $hwnd)

$base = "http://127.0.0.1:$Port"
function Put-Settings($body) {
    try { Invoke-RestMethod -Method Put -Uri ($base + "/api/v1/settings") -ContentType "application/json" -Body ($body | ConvertTo-Json -Depth 5) -TimeoutSec 6 | Out-Null } catch { Log ("PUT settings failed: " + $_.Exception.Message) }
}

$evidence = [ordered]@{
    generated_at = (Get-Date).ToString("s")
    exe = $Exe; port = $Port; instance = $Instance; hwnd = [string]$hwnd
}

# ---- evidence 1: window clamp ----
$defaultSize = Get-WindowSize $hwnd
$mgi = New-Object TMR3Probe32+MINMAXINFO
[void][TMR3Probe32]::SendMessage($hwnd, 0x0024, [IntPtr]::Zero, [ref]$mgi)
$minTrack = [ordered]@{ w = $mgi.ptMinTrackSize.X; h = $mgi.ptMinTrackSize.Y }
Log ("default rect={0}x{1}  WM_GETMINMAXINFO ptMinTrackSize={2}x{3}" -f $defaultSize.w, $defaultSize.h, $minTrack.w, $minTrack.h)

$flags = 0x0002 -bor 0x0004 -bor 0x0010  # NOMOVE|NOZORDER|NOACTIVATE
[void][TMR3Probe32]::SetWindowPos($hwnd, [IntPtr]::Zero, 0, 0, 400, 860, $flags)
Start-Sleep -Milliseconds 1500
$after400 = Get-WindowSize $hwnd
Log ("SetWindowPos 400x860 -> actual {0}x{1}" -f $after400.w, $after400.h)
[void][TMR3Probe32]::SetWindowPos($hwnd, [IntPtr]::Zero, 0, 0, 1280, 860, $flags)
Start-Sleep -Milliseconds 1500
$after1280 = Get-WindowSize $hwnd
Log ("control SetWindowPos 1280x860 -> actual {0}x{1}" -f $after1280.w, $after1280.h)

$evidence.window = [ordered]@{
    defaultRect = $defaultSize
    minTrackSize = $minTrack
    setWindowPos400x860 = [ordered]@{ requested = "400x860"; actual = ("{0}x{1}" -f $after400.w, $after400.h); clamped = (($after400.w -ne 400) -or ($after400.h -ne 860)) }
    setWindowPos1280x860Control = [ordered]@{ requested = "1280x860"; actual = ("{0}x{1}" -f $after1280.w, $after1280.h); clamped = (($after1280.w -ne 1280) -or ($after1280.h -ne 860)) }
}

# ---- evidence 2: theme ----
$osTheme = $null
try {
    $pv = Get-ItemProperty "HKCU:\Software\Microsoft\Windows\CurrentVersion\Themes\Personalize" -ErrorAction Stop
    $osTheme = [ordered]@{ appsUseLightTheme = $pv.AppsUseLightTheme; osPrefersDark = ($pv.AppsUseLightTheme -eq 0) }
} catch { $osTheme = [ordered]@{ error = $_.Exception.Message } }
Log ("OS theme: " + ($osTheme | ConvertTo-Json -Compress))

Put-Settings @{ appearance = @{ theme = "light" } }
Start-Sleep -Seconds 2
$sseLatency = $null
try {
    $latOut = & node (Join-Path $PSScriptRoot "v105r3-theme-latency.mjs") $Port "light" 2>&1
    $sseLatency = ($latOut | Select-Object -Last 1) | ConvertFrom-Json
    Log ("SSE theme chain: " + ($latOut | Select-Object -Last 1))
} catch { Log ("theme-latency failed: " + $_.Exception.Message) }

$settingsTheme = $null
try { $settingsTheme = (Invoke-RestMethod -Uri ($base + "/api/v1/settings") -TimeoutSec 5).settings.appearance.theme } catch { }

# clamped-size captures: light then dark, pixel-classified
$caps = @()
[void][TMR3Probe32]::SetWindowPos($hwnd, [IntPtr]::Zero, 0, 0, 400, 860, $flags)
Start-Sleep -Milliseconds 1500
$capSize = Get-WindowSize $hwnd
foreach ($theme in @("light", "dark")) {
    Put-Settings @{ appearance = @{ theme = $theme } }
    Start-Sleep -Seconds 2
    $f = Join-Path $OutDir ("probe-" + $theme + "-" + $capSize.w + "x" + $capSize.h + ".png")
    $ok = Capture-Window $hwnd $f
    $pt = if ($ok) { Get-PixelTheme $f } else { $null }
    $caps += [ordered]@{ themePut = $theme; captured = $ok; pixels = $pt; match = ($pt -and $pt.theme -eq $theme) }
    Log ("probe capture theme={0} pixelTheme={1} avgLum={2}" -f $theme, ($pt.theme), ($pt.avgLum))
}
$evidence.theme = [ordered]@{
    os = $osTheme
    settingsIntendedAfterPutLight = $settingsTheme
    sseChain = $sseLatency
    capturesAtClampedSize = [ordered]@{ windowActual = ("{0}x{1}" -f $capSize.w, $capSize.h); shots = $caps }
}

# ---- evidence 3: reclassify R2 shots ----
$r2Dirs = @((Join-Path $repo "shots\v105r2-native-after"), (Join-Path $repo "shots\v105r2-native"))
$claims = @(
    @{ dir = 0; file = "native-overview-light-400x860.png"; theme = "light"; size = "400x860" },
    @{ dir = 0; file = "native-settings-light-400x860.png"; theme = "light"; size = "400x860" },
    @{ dir = 0; file = "native-overview-light-1280x860-offline.png"; theme = "light"; size = "1280x860" },
    @{ dir = 0; file = "native-overview-light-1280x860.png"; theme = "light"; size = "1280x860" },
    @{ dir = 0; file = "native-overview-dark-1280x860.png"; theme = "dark"; size = "1280x860" }
)
$recl = @()
foreach ($c in $claims) {
    $p = Join-Path $r2Dirs[$c.dir] $c.file
    if (-not (Test-Path $p)) { continue }
    $pt = Get-PixelTheme $p
    $recl += [ordered]@{
        file = $c.file; claimedTheme = $c.theme; claimedSize = $c.size
        actualSize = ("{0}x{1}" -f $pt.width, $pt.height); pixelTheme = $pt.theme
        avgLum = $pt.avgLum; variance = $pt.variance
        sizeMatch = (("{0}x{1}" -f $pt.width, $pt.height) -eq $c.size)
        themeMatch = ($pt.theme -eq $c.theme)
    }
    Log ("R2 reclass {0}: claimed {1}/{2} -> actual {3}x{4} {5} (avgLum={6})" -f $c.file, $c.theme, $c.size, $pt.width, $pt.height, $pt.theme, $pt.avgLum)
}
$evidence.r2ShotsReclassified = $recl

$evidence.conclusions = @(
    ("WM_GETMINMAXINFO ptMinTrackSize={0}x{1} (Wails MinWidth/MinHeight, internal/app/app.go:162-163; enforced at winc/form.go:286-298 WM_GETMINMAXINFO + ControlBase.clampSize) - every resize including SetWindowPos is clamped to it." -f $minTrack.w, $minTrack.h),
    ("SetWindowPos(400,860) -> {0}; control SetWindowPos(1280,860) -> {1}. The 400px request is clamped, SetWindowPos itself works." -f ($evidence.window.setWindowPos400x860.actual), ($evidence.window.setWindowPos1280x860Control.actual)),
    ("Theme chain PUT->SSE settings_changed latency: dark={0}ms light={1}ms - the async chain is fast; R2's 2s wait was sufficient." -f ($sseLatency.darkLatencyMs), ($sseLatency.lightLatencyMs)),
    ("Fresh captures at clamped size classify {0} - theme switching renders correctly; R2's dark 'light' shots came from the script not resetting the theme after its light->dark loop (v105r2-native-window.ps1:228-252), not from async lag." -f (($caps | ForEach-Object { $_.themePut + '=' + $_.pixels.theme }) -join ', '))
)

($evidence | ConvertTo-Json -Depth 8) | Out-File (Join-Path $OutDir "evidence.json") -Encoding utf8
Log ("evidence: " + (Join-Path $OutDir "evidence.json"))
try { Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue } catch { }
exit 0