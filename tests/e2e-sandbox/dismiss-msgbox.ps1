# Dismiss a Windows message box owned by a given process.
# Finds top-level windows of class #32770 (standard dialog) belonging to
# -TargetPid and posts WM_CLOSE (equivalent to clicking OK). Used by the
# part5 port-in-use scenario to clear the "port already in use" MessageBoxW
# that TokenMonitor shows when a second instance fails to bind the port.
param([int]$TargetPid)

Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
using System.Text;
public class MsgboxDismiss {
  public delegate bool EnumWindowsProc(IntPtr hWnd, IntPtr lParam);
  [DllImport("user32.dll")] public static extern bool EnumWindows(EnumWindowsProc cb, IntPtr lParam);
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint pid);
  [DllImport("user32.dll")] public static extern int GetClassName(IntPtr hWnd, StringBuilder lp, int n);
  [DllImport("user32.dll")] public static extern IntPtr SendMessage(IntPtr hWnd, int msg, IntPtr wp, IntPtr lp);
}
"@

$script:count = 0
$cb = [MsgboxDismiss+EnumWindowsProc] {
  param($h, $l)
  $p = 0
  [MsgboxDismiss]::GetWindowThreadProcessId($h, [ref]$p) | Out-Null
  if ($p -eq $TargetPid) {
    $sb = New-Object Text.StringBuilder 256
    [MsgboxDismiss]::GetClassName($h, $sb, 256) | Out-Null
    if ($sb.ToString() -eq '#32770') {
      [MsgboxDismiss]::SendMessage($h, 0x0010, [IntPtr]::Zero, [IntPtr]::Zero) | Out-Null  # WM_CLOSE
      $script:count++
    }
  }
  return $true
}
[MsgboxDismiss]::EnumWindows($cb, [IntPtr]::Zero) | Out-Null
Write-Output $script:count