# v105r3-native-diag.ps1 - one-shot diagnostic for the R3 native capture
# anomalies (nav not-found + theme flapping). Launches an isolated instance and
# runs N rounds of: PUT theme -> server GET -> window capture -> pixel classify
# -> UIA tree dump. Prints a per-round table so server-side vs client-side vs
# UIA failures can be separated. ASCII only.
param(
    [int]$Port = 9205,
    [string]$Instance = "v105r3diag",
    [string]$Exe = "",
    [int]$Rounds = 5
)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }
if ($Exe -eq "") { $Exe = Join-Path $repo "tmp\v105r3-e\TokenMonitor.exe" }
if (-not (Test-Path $Exe)) { Write-Host "ERROR: exe not found $Exe"; exit 2 }
function Log([string]$m) { Write-Host ("[{0:HH:mm:ss}] {1}" -f (Get-Date), $m) }

Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public class TMDiag32 {
  [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr hWnd, out RECT rect);
  [DllImport("user32.dll")] public static extern bool SetWindowPos(IntPtr hWnd, IntPtr after, int x, int y, int cx, int cy, uint flags);
  [DllImport("user32.dll")] public static extern bool EnumWindows(EnumWindowsProc cb, IntPtr lParam);
  [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr hWnd);
  [DllImport("user32.dll")] public static extern int GetClassName(IntPtr hWnd, System.Text.StringBuilder buf, int max);
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint pid);
  public delegate bool EnumWindowsProc(IntPtr hWnd, IntPtr lParam);
  [StructLayout(LayoutKind.Sequential)] public struct RECT { public int Left, Top, Right, Bottom; }
}
"@
Add-Type -AssemblyName UIAutomationClient
Add-Type -AssemblyName UIAutomationTypes
Add-Type -AssemblyName System.Drawing

function Find-WailsWindow([int]$expectPid) {
    $script:F = [IntPtr]::Zero
    $cb = [TMDiag32+EnumWindowsProc]{
        param($h, $l)
        $p = 0
        [void][TMDiag32]::GetWindowThreadProcessId($h, [ref]$p)
        if ($p -eq $expectPid -and [TMDiag32]::IsWindowVisible($h)) {
            $sb = New-Object System.Text.StringBuilder 256
            [void][TMDiag32]::GetClassName($h, $sb, 256)
            if ($sb.ToString() -eq 'wailsWindow') { $script:F = $h; return $false }
        }
        return $true
    }
    [void][TMDiag32]::EnumWindows($cb, [IntPtr]::Zero)
    return $script:F
}

function Get-PixelTheme([string]$file) {
    $bmp = New-Object System.Drawing.Bitmap($file)
    try {
        $w = $bmp.Width; $h = $bmp.Height
        $top = 40
        $sum = 0.0; $n = 0
        for ($iy = 0; $iy -lt 6; $iy++) {
            for ($ix = 0; $ix -lt 6; $ix++) {
                $x = 10 + [int](($w - 20) * ($ix + 0.5) / 6)
                $y = $top + [int](($h - $top - 20) * ($iy + 0.5) / 6)
                if ($x -lt 0 -or $x -ge $w -or $y -lt $top -or $y -ge $h) { continue }
                $c = $bmp.GetPixel($x, $y)
                $sum += 0.299 * $c.R + 0.587 * $c.G + 0.114 * $c.B; $n++
            }
        }
        if ($n -eq 0) { return "none" }
        $avg = $sum / $n
        if ($avg -ge 140) { return "light($([Math]::Round($avg)))" }
        if ($avg -le 90) { return "dark($([Math]::Round($avg)))" }
        return "mixed($([Math]::Round($avg)))"
    } finally { $bmp.Dispose() }
}

# ---- launch ----
$ad = Join-Path $repo ("tmp\v105-" + $Instance + "-appdata")
if (-not (Test-Path (Join-Path $ad "TokenMonitor"))) { New-Item -ItemType Directory -Force -Path (Join-Path $ad "TokenMonitor") | Out-Null }
$cfg = [ordered]@{
    demo_mode = $false
    engine = [ordered]@{ type = "basalt"; base_url = "http://127.0.0.1:9091" }
    collection = [ordered]@{ engine_interval_ms = 1000; hardware_interval_ms = 2000; slots_interval_ms = 1000 }
    network = [ordered]@{ lan_enabled = $false; port = $Port; bind_address = "127.0.0.1" }
    appearance = [ordered]@{ theme = "light" }
    desktop = [ordered]@{ close_to_tray = $true; start_minimized = $false }
}
[System.IO.File]::WriteAllText((Join-Path $ad "TokenMonitor\config.json"), ($cfg | ConvertTo-Json -Depth 6), (New-Object System.Text.UTF8Encoding($false)))
$stale = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
if ($stale) { Stop-Process -Id ([int]$stale.OwningProcess) -Force -ErrorAction SilentlyContinue; Start-Sleep -Milliseconds 800 }
$env:TM_INSTANCE = $Instance
$env:APPDATA = $ad
$proc = Start-Process $Exe -PassThru -RedirectStandardOutput (Join-Path $ad "diag.out") -RedirectStandardError (Join-Path $ad "diag.err")
$healthy = $false
for ($w = 0; $w -lt 60; $w++) {
    Start-Sleep -Milliseconds 500
    try { $h = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $Port) -TimeoutSec 2; if ($h.status) { $healthy = $true; break } } catch { }
}
if (-not $healthy) { Log "ERROR: no health"; exit 1 }
Start-Sleep -Seconds 4
$hwnd = [IntPtr]::Zero
for ($w = 0; $w -lt 20; $w++) { $hwnd = Find-WailsWindow ([int]$proc.Id); if ($hwnd -ne [IntPtr]::Zero) { break }; Start-Sleep -Milliseconds 1000 }
if ($hwnd -eq [IntPtr]::Zero) { Log "ERROR: no window"; exit 1 }
Log ("window ready hwnd=" + $hwnd)

$base = "http://127.0.0.1:$Port"
$diagDir = Join-Path $repo "shots\v105r3-native-diag"
if (-not (Test-Path $diagDir)) { New-Item -ItemType Directory -Force -Path $diagDir | Out-Null }

$root = [System.Windows.Automation.AutomationElement]::RootElement
function Find-UiaWindow([IntPtr]$hwnd) {
    try {
        $tops = $root.FindAll([System.Windows.Automation.TreeScope]::Children, [System.Windows.Automation.Condition]::TrueCondition)
        $hn = [int64]$hwnd
        foreach ($el in $tops) { if ([int64]$el.Current.NativeWindowHandle -eq $hn) { return $el } }
    } catch { }
    return $null
}

for ($r = 1; $r -le $Rounds; $r++) {
    $theme = if ($r % 2 -eq 1) { "dark" } else { "light" }
    try { Invoke-RestMethod -Method Put -Uri ($base + "/api/v1/settings") -ContentType "application/json" -Body (@{ appearance = @{ theme = $theme } } | ConvertTo-Json -Depth 4) -TimeoutSec 6 | Out-Null } catch { Log ("PUT failed: " + $_.Exception.Message) }
    Start-Sleep -Seconds 3
    $serverTheme = "?"
    try { $serverTheme = (Invoke-RestMethod -Uri ($base + "/api/v1/settings") -TimeoutSec 5).settings.appearance.theme } catch { }
    $r0 = New-Object TMDiag32+RECT
    [void][TMDiag32]::GetWindowRect($hwnd, [ref]$r0)
    $bmp = New-Object System.Drawing.Bitmap (($r0.Right - $r0.Left)), (($r0.Bottom - $r0.Top))
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $f = Join-Path $diagDir ("round{0}-{1}.png" -f $r, $theme)
    try { $g.CopyFromScreen($r0.Left, $r0.Top, 0, 0, $bmp.Size); $bmp.Save($f, [System.Drawing.Imaging.ImageFormat]::Png) } finally { $g.Dispose(); $bmp.Dispose() }
    $px = Get-PixelTheme $f
    $win = Find-UiaWindow $hwnd
    $uiaInfo = "no-uia-window"
    if ($win) {
        $desc = $win.FindAll([System.Windows.Automation.TreeScope]::Descendants, [System.Windows.Automation.Condition]::TrueCondition)
        $names = @($desc | ForEach-Object { [string]$_.Current.Name } | Where-Object { $_ })
        $hl = @($desc | Where-Object { [string]$_.Current.ControlType.ProgrammaticName -eq 'ControlType.Hyperlink' } | ForEach-Object { [string]$_.Current.Name })
        $hasNav = @($names | Where-Object { $_ -in @("概览", "用量", "系统", "设置") })
        $uiaInfo = "desc=$($names.Count) hl=$($hl.Count) navNames=[$($hasNav -join ',')] firstNames=[$(($names | Select-Object -First 12) -join '|')]"
    }
    Log ("round {0}: put={1} server={2} pixels={3} uia: {4}" -f $r, $theme, $serverTheme, $px, $uiaInfo)
    Start-Sleep -Seconds 7
}
Log "=== diag.err tail ==="
Get-Content (Join-Path $ad "diag.err") | Select-Object -Last 10
try { Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue } catch { }
exit 0