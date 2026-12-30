# probe-window-timing.ps1 - poll window list of a freshly launched TokenMonitor.
# Reveals: real class name (ushort buffer, no StringBuilder quirk), visibility
# timing vs startup (OnStartup hypothesis), and when Restore applies.
param([string]$ExePath = "")
$ErrorActionPreference = "Stop"
Add-Type -TypeDefinition @'
using System;
using System.Text;
using System.Runtime.InteropServices;
public class WinPoll {
    public delegate bool EnumProc(IntPtr h, IntPtr l);
    [DllImport("user32.dll")] public static extern bool EnumWindows(EnumProc cb, IntPtr l);
    [DllImport("user32.dll", CharSet=CharSet.Unicode)]
    public static extern int GetClassNameW(IntPtr h, IntPtr buf, int n);
    [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr h);
    [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
    [StructLayout(LayoutKind.Sequential)] public struct RECT { public int L, T, R, B; }
    [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
    public static string Dump(uint pid) {
        var sb = new StringBuilder();
        EnumWindows(delegate(IntPtr h, IntPtr l) {
            uint p; GetWindowThreadProcessId(h, out p);
            if (p == pid) {
                IntPtr buf = Marshal.AllocHGlobal(512);
                int n = GetClassNameW(h, buf, 256);
                string cls = "";
                if (n > 0) { short[] us = new short[n]; Marshal.Copy(buf, us, 0, n); cls = new string((char[])System.Linq.Enumerable.ToArray(System.Linq.Enumerable.Select(System.Linq.Enumerable.Range(0, n), i => (char)us[i]))); }
                Marshal.FreeHGlobal(buf);
                RECT r; GetWindowRect(h, out r);
                sb.Append(string.Format("[hwnd={0} vis={1} class='{2}' rect=({3},{4},{5},{6})] ", h, IsWindowVisible(h), cls, r.L, r.T, r.R, r.B));
            }
            return true;
        }, IntPtr.Zero);
        return sb.ToString();
    }
}
'@
$root = Split-Path -Parent $PSScriptRoot
if (-not $ExePath) { $ExePath = Join-Path $root "release\TokenMonitor.exe" }
$wsPath = Join-Path $env:APPDATA "TokenMonitor\window-state.json"
$seed = '{"x":120,"y":90,"width":1000,"height":680,"maximized":false,"dpi":96,"monitor":"seeded"}'
[System.IO.File]::WriteAllText($wsPath, $seed, [System.Text.UTF8Encoding]::new($false))
"seeded state: $seed"
$proc = Start-Process $ExePath -PassThru
$t0 = Get-Date
for ($i = 0; $i -lt 40; $i++) {
    Start-Sleep -Milliseconds 250
    $el = [int]((Get-Date) - $t0).TotalMilliseconds
    $p = Get-Process -Id $proc.Id -ErrorAction SilentlyContinue
    if (-not $p) { "t=${el}ms PROCESS GONE"; break }
    $ws = if (Test-Path $wsPath) { (Get-Item $wsPath).LastWriteTime.ToString("HH:mm:ss.fff") } else { "none" }
    "t=${el}ms ws=$ws " + [WinPoll]::Dump([uint32]$proc.Id)
}
$p = Get-Process -Id $proc.Id -ErrorAction SilentlyContinue
if ($p) {
    $p.CloseMainWindow() | Out-Null
    $p.WaitForExit(10000) | Out-Null
    "closed; exit=$($p.HasExited)"
    Start-Sleep -Milliseconds 500
    if (Test-Path $wsPath) { "final state: " + [System.IO.File]::ReadAllText($wsPath) }
}