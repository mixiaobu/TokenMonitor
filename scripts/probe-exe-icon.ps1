# probe-exe-icon.ps1 — 核实 EXE/ICO 嵌入图标(§10 验证工具)
#
# 用途:从 EXE/ICO 资源里取出图标组的像素,比较两个文件的图标是否相同
# (发布前核实「新图标已替换旧默认图标」),或把像素渲染成 PNG 目检。
# 原理:EXE → LoadLibraryEx(LOAD_LIBRARY_AS_DATAFILE) + EnumResourceNames
# 枚举 RT_GROUP_ICON(类型 14)拿到真实组 ID + LoadImage(MAKEINTRESOURCE,
# 指定尺寸);.ico 文件 → LoadImage(LR_LOADFROMFILE)。像素提取走
# Icon.FromHandle → ToBitmap → LockBits(GDI 图标位图对 GetDIBits 不友好)。
#
# 用法:
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\probe-exe-icon.ps1 -CompareA old.exe -CompareB new.exe
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\probe-exe-icon.ps1 -CompareA new.exe -DumpPath icon-256.png -DumpSize 256
param(
    [Parameter(Mandatory = $true)][string]$CompareA,
    [string]$CompareB = '',
    [int]$Size = 32,
    [string]$DumpPath,
    [int]$DumpSize = 256
)

$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;

public static class IconProbe {
    [StructLayout(LayoutKind.Sequential)]
    public struct ICONINFO { public int fIcon; public IntPtr xHotspot; public IntPtr yHotspot; public IntPtr hbmMask; public IntPtr hbmColor; }

    public delegate bool EnumResNameProc(IntPtr hModule, IntPtr lpszType, IntPtr lpszName, IntPtr lParam);

    const uint LOAD_LIBRARY_AS_DATAFILE = 0x00000002;
    const int IMAGE_ICON = 1;
    const uint LR_LOADFROMFILE = 0x00000010;
    const int RT_GROUP_ICON_ID = 14;

    [DllImport("kernel32.dll", CharSet = CharSet.Unicode)]
    public static extern IntPtr LoadLibraryEx(string fileName, IntPtr hFile, uint flags);
    [DllImport("kernel32.dll", CharSet = CharSet.Unicode)]
    public static extern bool EnumResourceNames(IntPtr hModule, IntPtr lpszType, EnumResNameProc lpEnumFunc, IntPtr lParam);
    [DllImport("user32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    public static extern IntPtr LoadImage(IntPtr hInst, IntPtr name, int type, int cx, int cy, uint flags);
    [DllImport("user32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    public static extern IntPtr LoadImage(IntPtr hInst, string name, int type, int cx, int cy, uint flags);
    [DllImport("user32.dll")]
    public static extern bool DestroyIcon(IntPtr hIcon);
    [DllImport("kernel32.dll")]
    public static extern bool FreeLibrary(IntPtr hLib);

    // 枚举 RT_GROUP_ICON 组 ID,返回第一个;名字型(字符串)组图标不支持。
    static int firstGroupIconId(IntPtr hLib) {
        int[] found = new int[1];
        EnumResNameProc cb = delegate(IntPtr hModule, IntPtr lpszType, IntPtr lpszName, IntPtr lParam) {
            long v = lpszName.ToInt64();
            found[0] = v <= 0xFFFF ? (int)v : -1;
            return false; // 停枚举
        };
        if (!EnumResourceNames(hLib, (IntPtr)RT_GROUP_ICON_ID, cb, IntPtr.Zero) && found[0] == 0)
            throw new Exception("EnumResourceNames(RT_GROUP_ICON) failed");
        if (found[0] == 0) throw new Exception("no RT_GROUP_ICON resource");
        return found[0];
    }

    // 载入图标句柄(size x size;EXE 取第一个图标组,.ico 直接读文件)。
    // 调用方用完必须 DestroyIcon。
    public static IntPtr LoadIcon(string path, int size) {
        bool isIco = path.EndsWith(".ico", StringComparison.OrdinalIgnoreCase);
        IntPtr hLib = IntPtr.Zero;
        try {
            IntPtr hIcon;
            if (isIco) {
                hIcon = LoadImage(IntPtr.Zero, path, IMAGE_ICON, size, size, LR_LOADFROMFILE);
                if (hIcon == IntPtr.Zero) throw new Exception("LoadImage(LR_LOADFROMFILE) failed: " + path);
            } else {
                hLib = LoadLibraryEx(path, IntPtr.Zero, LOAD_LIBRARY_AS_DATAFILE);
                if (hLib == IntPtr.Zero) throw new Exception("LoadLibraryEx failed: " + path);
                int id = firstGroupIconId(hLib);
                hIcon = LoadImage(hLib, (IntPtr)id, IMAGE_ICON, size, size, 0);
                if (hIcon == IntPtr.Zero) throw new Exception("LoadImage(group #" + id + ") failed: " + path);
            }
            return hIcon;
        } finally {
            if (hLib != IntPtr.Zero) FreeLibrary(hLib);
        }
    }
}
'@

function Get-IconPixels([string]$path, [int]$size) {
    $h = [IconProbe]::LoadIcon($path, $size)
    try {
        $icon = [System.Drawing.Icon]::FromHandle($h)
        $bmp = $icon.ToBitmap()
        try {
            $rect = New-Object System.Drawing.Rectangle(0, 0, $bmp.Width, $bmp.Height)
            $data = $bmp.LockBits($rect, [System.Drawing.Imaging.ImageLockMode]::ReadOnly, [System.Drawing.Imaging.PixelFormat]::Format32bppArgb)
            try {
                $bytes = New-Object byte[] ($data.Stride * $data.Height)
                [System.Runtime.InteropServices.Marshal]::Copy($data.Scan0, $bytes, 0, $bytes.Length)
                return @{ Width = $bmp.Width; Height = $bmp.Height; Stride = $data.Stride; Bytes = $bytes }
            } finally { $bmp.UnlockBits($data) }
        } finally { $bmp.Dispose() }
    } finally { [IconProbe]::DestroyIcon($h) | Out-Null }
}

function Resolve-Full([string]$p) { (Resolve-Path $p).Path }

if ($DumpPath) {
    $px = Get-IconPixels (Resolve-Full $CompareA) $DumpSize
    $bmp = New-Object System.Drawing.Bitmap($px.Width, $px.Height, [System.Drawing.Imaging.PixelFormat]::Format32bppArgb)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $rect = New-Object System.Drawing.Rectangle(0, 0, $px.Width, $px.Height)
    $gd = $bmp.LockBits($rect, [System.Drawing.Imaging.ImageLockMode]::WriteOnly, [System.Drawing.Imaging.PixelFormat]::Format32bppArgb)
    [System.Runtime.InteropServices.Marshal]::Copy($px.Bytes, 0, $gd.Scan0, $px.Bytes.Length)
    $bmp.UnlockBits($gd)
    $g.Dispose()
    $bmp.Save($DumpPath, [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host ("已导出 {0} ({1} x {2}, 源: {3})" -f $DumpPath, $px.Width, $px.Height, $CompareA)
    return
}

if (-not $CompareB) { throw "比较模式需要 -CompareB" }
$a = Get-IconPixels (Resolve-Full $CompareA) $Size
$b = Get-IconPixels (Resolve-Full $CompareB) $Size
if ($a.Width -ne $b.Width -or $a.Height -ne $b.Height) {
    Write-Host ("尺寸不同: A={0}x{1} B={2}x{3}" -f $a.Width, $a.Height, $b.Width, $b.Height) -ForegroundColor Yellow
    return
}
$shaA = (Get-FileHash -Algorithm SHA256 -InputStream ([System.IO.MemoryStream]::new($a.Bytes))).Hash
$shaB = (Get-FileHash -Algorithm SHA256 -InputStream ([System.IO.MemoryStream]::new($b.Bytes))).Hash
Write-Host ("A: {0}  像素SHA256={1}" -f (Split-Path $CompareA -Leaf), $shaA.Substring(0, 16))
Write-Host ("B: {0}  像素SHA256={1}" -f (Split-Path $CompareB -Leaf), $shaB.Substring(0, 16))
if ($shaA -eq $shaB) {
    Write-Host "结论:两文件在 ${Size}px 下的嵌入图标像素完全相同。" -ForegroundColor Yellow
} else {
    $diff = 0
    for ($i = 0; $i -lt $a.Bytes.Length; $i++) { if ($a.Bytes[$i] -ne $b.Bytes[$i]) { $diff++ } }
    Write-Host ("结论:图标不同(${Size}px, 差异字节 {0}/{1})→ 图标已被替换。" -f $diff, $a.Bytes.Length) -ForegroundColor Green
}