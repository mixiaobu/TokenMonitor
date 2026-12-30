# 验证「上次最大化 → 本次启动仍最大化」(任务书 §11)。
# 播种 maximized=true 的 window-state.json(无 BOM,与 Go json.Marshal 输出一致),
# 启动 release EXE,等 4s 后用 C# 静态 Dump 读 wailsWindow 矩形(期望 = 工作区),
# 关闭后打印落盘状态。
$ErrorActionPreference = 'Stop'
Add-Type -TypeDefinition @'
using System;
using System.Text;
using System.Runtime.InteropServices;
public class WMax {
    public delegate bool EnumProc(IntPtr h, IntPtr l);
    [DllImport("user32.dll")] public static extern bool EnumWindows(EnumProc cb, IntPtr l);
    [DllImport("user32.dll", CharSet=CharSet.Unicode)] public static extern int GetClassNameW(IntPtr h, IntPtr buf, int n);
    [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
    [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
    [StructLayout(LayoutKind.Sequential)] public struct RECT { public int L, T, R, B; }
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
                if (cls == "wailsWindow") {
                    RECT r; GetWindowRect(h, out r);
                    sb.Append(string.Format("wailsWindow hwnd={0} rect=({1},{2})-({3},{4}) size={5}x{6}", h, r.L, r.T, r.R, r.B, r.R - r.L, r.B - r.T));
                }
            }
            return true;
        }, IntPtr.Zero);
        return sb.ToString();
    }
}
'@
$root = Split-Path -Parent $PSScriptRoot
$exe = Join-Path $root 'release\TokenMonitor.exe'
$statePath = Join-Path $env:APPDATA 'TokenMonitor\window-state.json'

$seed = '{"x":300,"y":200,"width":900,"height":600,"maximized":true,"dpi":96,"monitor":"seeded"}'
[System.IO.File]::WriteAllText($statePath, $seed, [System.Text.UTF8Encoding]::new($false))
Write-Host "seeded: $seed"

$p = Start-Process -FilePath $exe -PassThru
Start-Sleep -Seconds 4
$d = [WMax]::Dump([uint32]$p.Id)
if ($d) { Write-Host $d } else { Write-Host 'wailsWindow NOT FOUND' }

[void]$p.CloseMainWindow()
$exited = $p.WaitForExit(10000)
Write-Host "closed; exit=$exited"
Write-Host ("final state: " + [System.IO.File]::ReadAllText($statePath))