# smoke-window.ps1 - window memory + health smoke test (ASCII only on purpose).
# Steps: seed a fake window-state.json -> launch release EXE -> check window
# rect (restore path), health version, window class names (findMainHwnd
# assumption), close -> verify state file rewritten.
param(
    [string]$ExePath = "",
    [int]$SeedX = 120,
    [int]$SeedY = 90,
    [int]$SeedW = 1000,
    [int]$SeedH = 680
)

$ErrorActionPreference = "Stop"
Add-Type -TypeDefinition @'
using System;
using System.Text;
using System.Runtime.InteropServices;
using System.Collections.Generic;
public class WinEnum {
    public delegate bool EnumProc(IntPtr h, IntPtr l);
    [DllImport("user32.dll")] public static extern bool EnumWindows(EnumProc cb, IntPtr l);
    [DllImport("user32.dll")] public static extern int GetClassNameW(IntPtr h, StringBuilder s, int n);
    [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr h);
    [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
    [StructLayout(LayoutKind.Sequential)] public struct RECT { public int L, T, R, B; }
    [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
    public static List<string> Dump(uint pid) {
        var list = new List<string>();
        EnumWindows(delegate(IntPtr h, IntPtr l) {
            uint p; GetWindowThreadProcessId(h, out p);
            if (p == pid) {
                var sb = new StringBuilder(256);
                GetClassNameW(h, sb, 256);
                RECT r; GetWindowRect(h, out r);
                list.Add(string.Format("hwnd={0} class='{1}' visible={2} rect=({3},{4})-({5},{6})",
                    h, sb, IsWindowVisible(h), r.L, r.T, r.R, r.B));
            }
            return true;
        }, IntPtr.Zero);
        return list;
    }
}
'@

$root = Split-Path -Parent $PSScriptRoot
if (-not $ExePath) { $ExePath = Join-Path $root "release\TokenMonitor.exe" }
$wsPath = Join-Path $env:APPDATA "TokenMonitor\window-state.json"

"== seed fake window-state.json =="
$seed = @{ x = $SeedX; y = $SeedY; width = $SeedW; height = $SeedH; maximized = $false; dpi = 96; monitor = "\\.\DISPLAY1" } | ConvertTo-Json -Compress
[System.IO.File]::WriteAllText($wsPath, $seed, [System.Text.UTF8Encoding]::new($false))
"seeded: $seed"

"== launch =="
$proc = Start-Process $ExePath -PassThru
Start-Sleep -Seconds 7
$p = Get-Process -Id $proc.Id -ErrorAction SilentlyContinue
if (-not $p) { "PROCESS DIED EARLY"; exit 1 }
"PID=$($p.Id) Title='$($p.MainWindowTitle)'"

"== windows of this PID =="
[WinEnum]::Dump([uint32]$p.Id) | ForEach-Object { "  $_" }

"== health =="
try {
    $h = Invoke-RestMethod "http://127.0.0.1:9191/api/v1/health" -TimeoutSec 5
    "health: status=$($h.status) version=$($h.version) demo=$($h.demoMode)$($h.demo_mode)"
} catch {
    "health request failed: $_"
}

"== close =="
$p.CloseMainWindow() | Out-Null
$p.WaitForExit(10000) | Out-Null
"exited=$($p.HasExited)"
Start-Sleep -Seconds 1

"== state file after close =="
if (Test-Path $wsPath) {
    $after = [System.IO.File]::ReadAllText($wsPath)
    "state: $after"
    "mtime: $((Get-Item $wsPath).LastWriteTime.ToString('HH:mm:ss'))"
} else {
    "state file MISSING"
}