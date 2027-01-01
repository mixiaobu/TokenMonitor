# v105-tray-shot.ps1 - tray menu deliverable screenshot via message injection (Agent F).
#
# Finds the TokenMonitor tray message window (class TokenMonitorTrayWindow) that
# belongs to the instance listening on -Port, moves the cursor to a fixed point,
# posts the internal wmTrayMenu message (0x8002 = wmApp+2, see
# internal/tray/tray_windows.go), waits for the Win32 TrackPopupMenu popup,
# captures the menu region, then clicks outside to close the menu.
#
# Usage (repo root):
#   powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v105-tray-shot.ps1
#   powershell.exe ... -File scripts\v105-tray-shot.ps1 -Port 9197 -Out shots\v105-deliver\tray-menu.png
# ASCII only.
param(
    [int]$Port = 9197,
    [string]$Out = ''
)
$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
if ($Out -eq '') { $Out = Join-Path $repo 'shots\v105-deliver\tray-menu.png' }
$outDir = Split-Path -Parent $Out
if ($outDir -and -not (Test-Path $outDir)) { New-Item -ItemType Directory -Force -Path $outDir | Out-Null }

$conn = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
if (-not $conn) { Write-Host "ERROR: no listener on port $Port"; exit 1 }
$targetPid = [int]$conn.OwningProcess

Add-Type @"
using System;
using System.Runtime.InteropServices;
using System.Text;
public class TMTrayShot {
  [DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
  [DllImport("user32.dll")] public static extern bool PostMessageW(IntPtr hwnd, uint msg, IntPtr w, IntPtr l);
  [DllImport("user32.dll")] public static extern int GetSystemMetrics(int idx);
  [DllImport("user32.dll")] public static extern void mouse_event(uint flags, uint dx, uint dy, uint data, IntPtr extra);
  [DllImport("user32.dll", CharSet=CharSet.Unicode)] public static extern int GetClassNameW(IntPtr hwnd, StringBuilder buf, int max);
  [DllImport("kernel32.dll")] public static extern IntPtr OpenThread(uint access, bool inherit, uint tid);
  [DllImport("kernel32.dll")] public static extern bool CloseHandle(IntPtr h);
  [DllImport("user32.dll")] public static extern bool EnumThreadWindows(uint tid, EnumWindowsProc cb, IntPtr lparam);
  public delegate bool EnumWindowsProc(IntPtr hwnd, IntPtr lparam);
}
"@

# Locate the tray window via EnumThreadWindows: the tray window is a hidden
# top-level window (no WS_VISIBLE) and this environment's Z-order enumeration
# (FindWindowExW) returns nothing, so thread enumeration is the reliable lane.
$script:trayHits = @()
$cb = [TMTrayShot+EnumWindowsProc] {
    param($hwnd, $lp)
    $sb = New-Object System.Text.StringBuilder 64
    [void][TMTrayShot]::GetClassNameW($hwnd, $sb, 64)
    if ($sb.ToString() -eq 'TokenMonitorTrayWindow') { $script:trayHits += $hwnd }
    return $true
}
$hwnd = [IntPtr]::Zero
foreach ($t in (Get-Process -Id $targetPid).Threads) {
    $th = [TMTrayShot]::OpenThread(0x0800, $false, [uint32]$t.Id)
    if ($th -eq [IntPtr]::Zero) { continue }
    [void][TMTrayShot]::EnumThreadWindows([uint32]$t.Id, $cb, [IntPtr]::Zero)
    [void][TMTrayShot]::CloseHandle($th)
    if ($script:trayHits.Count -gt 0) { $hwnd = $script:trayHits[0]; break }
}
if ($hwnd -eq [IntPtr]::Zero) { Write-Host "ERROR: no TokenMonitorTrayWindow for pid $targetPid"; exit 1 }

$sw = [TMTrayShot]::GetSystemMetrics(0)
$sh = [TMTrayShot]::GetSystemMetrics(1)
$x = $sw - 400
$y = $sh - 280
[void][TMTrayShot]::SetCursorPos($x, $y)
Start-Sleep -Milliseconds 300
[void][TMTrayShot]::PostMessageW($hwnd, 0x8002, [IntPtr]::Zero, [IntPtr]::Zero)
Start-Sleep -Milliseconds 900

Add-Type -AssemblyName System.Drawing
$rx = [Math]::Max(0, $x - 30)
$ry = [Math]::Max(0, $y - 30)
$rw = [Math]::Min(340, $sw - $rx)
$rh = [Math]::Min(200, $sh - $ry)
$bmp = New-Object System.Drawing.Bitmap $rw, $rh
$g = [System.Drawing.Graphics]::FromImage($bmp)
$g.CopyFromScreen($rx, $ry, 0, 0, (New-Object System.Drawing.Size $rw, $rh))
$bmp.Save($Out, [System.Drawing.Imaging.ImageFormat]::Png)
$g.Dispose()
$bmp.Dispose()

# close the menu: click outside it
$cx = $x + 320
if ($cx -ge $sw - 10) { $cx = [Math]::Max(10, $x - 150) }
$cy = $y + 40
[void][TMTrayShot]::SetCursorPos($cx, $cy)
Start-Sleep -Milliseconds 100
[void][TMTrayShot]::mouse_event(0x0002, 0, 0, 0, [IntPtr]::Zero)
[void][TMTrayShot]::mouse_event(0x0004, 0, 0, 0, [IntPtr]::Zero)

Write-Output ("tray hwnd={0} pid={1} menu_at=({2},{3}) region=({4},{5})+{6}x{7} out={8}" -f $hwnd, $targetPid, $x, $y, $rx, $ry, $rw, $rh, $Out)
