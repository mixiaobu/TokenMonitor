# gen-icon.ps1 — 生成 TokenMonitor 应用图标(任务书 §10)。
#
# 矢量源:build/icon.svg(品牌蓝 #2563EB 圆角方块 + 三根递增白色圆角柱,
# 几何与 frontend/src/App.vue 顶栏 logo 一致,24 网格)。
# 本脚本用 System.Drawing 按同一几何逐尺寸绘制(无 SVG 光栅化依赖),产出:
#   build/appicon.png      1024x1024(Wails 生成窗口图标/favicon 的源)
#   build/windows/icon.ico 16/24/32/48/64/128/256 多尺寸(PNG 压缩条目,
#                          Win Vista+ 通用;wails build 经 winres 嵌入 EXE)
# 幂等:重复运行覆盖产物。运行:pwsh -File scripts\gen-icon.ps1
# (需在项目根目录执行,或从任意目录执行——脚本按自身路径定位项目根。)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot   # 项目根(scripts\ 的上一级)
Add-Type -AssemblyName System.Drawing

# 品牌色(design-system.md --brand)
$brand = [System.Drawing.Color]::FromArgb(255, 37, 99, 235)   # #2563EB
$white = [System.Drawing.Color]::White

# 24 网格几何(与 build/icon.svg、App.vue 完全一致)
$bgRadius   = 5.333                                   # 背景圆角(≈22.2%)
$bars = @(
    @{ X = 3.5;  Y = 13.0; W = 4.4; H = 7.5;  R = 1.4 },  # 短柱
    @{ X = 9.8;  Y = 8.5;  W = 4.4; H = 12.0; R = 1.4 },  # 中柱
    @{ X = 16.1; Y = 4.0;  W = 4.4; H = 16.5; R = 1.4 }   # 长柱
)

function New-RoundedRectPath {
    param([double]$X, [double]$Y, [double]$W, [double]$H, [double]$R)
    $path = New-Object System.Drawing.Drawing2D.GraphicsPath
    $d = $R * 2
    $path.AddArc($X, $Y, $d, $d, 180, 90)
    $path.AddArc($X + $W - $d, $Y, $d, $d, 270, 90)
    $path.AddArc($X + $W - $d, $Y + $H - $d, $d, $d, 0, 90)
    $path.AddArc($X, $Y + $H - $d, $d, $d, 90, 90)
    $path.CloseFigure()
    return $path
}

function New-IconBitmap {
    param([int]$Size)
    $bmp = New-Object System.Drawing.Bitmap($Size, $Size)
    $bmp.SetResolution(96, 96)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    try {
        $g.SmoothingMode = [System.Drawing.Drawing2D.SmoothingMode]::AntiAlias
        $g.InterpolationMode = [System.Drawing.Drawing2D.InterpolationMode]::HighQualityBicubic
        $g.PixelOffsetMode = [System.Drawing.Drawing2D.PixelOffsetMode]::HighQuality
        $g.Clear([System.Drawing.Color]::Transparent)
        $scale = $Size / 24.0
        # 品牌蓝圆角底(24 网格 × scale)
        $bg = New-RoundedRectPath -X 0 -Y 0 -W (24 * $scale) -H (24 * $scale) -R ($bgRadius * $scale)
        try { $g.FillPath((New-Object System.Drawing.SolidBrush($brand)), $bg) } finally { $bg.Dispose() }
        # 三根递增白色圆角柱
        foreach ($b in $bars) {
            $p = New-RoundedRectPath -X ($b.X * $scale) -Y ($b.Y * $scale) -W ($b.W * $scale) -H ($b.H * $scale) -R ($b.R * $scale)
            try { $g.FillPath((New-Object System.Drawing.SolidBrush($white)), $p) } finally { $p.Dispose() }
        }
    } finally {
        $g.Dispose()
    }
    return $bmp
}

function Save-PngBytes {
    param($Bmp)
    $ms = New-Object System.IO.MemoryStream
    try {
        $Bmp.Save($ms, [System.Drawing.Imaging.ImageFormat]::Png)
        return $ms.ToArray()
    } finally { $ms.Dispose() }
}

# ---- 1) build/appicon.png(1024x1024)----
$png1024 = New-IconBitmap -Size 1024
try {
    $appIconPath = Join-Path $root 'build\appicon.png'
    $png1024.Save($appIconPath, [System.Drawing.Imaging.ImageFormat]::Png)
    Write-Host "已生成 $appIconPath (1024x1024)"
} finally { $png1024.Dispose() }

# ---- 2) build/windows/icon.ico(16/24/32/48/64/128/256,PNG 条目)----
$sizes = @(16, 24, 32, 48, 64, 128, 256)
$pngs = @{}
foreach ($s in $sizes) {
    $bmp = New-IconBitmap -Size $s
    try { $pngs[$s] = Save-PngBytes -Bmp $bmp } finally { $bmp.Dispose() }
}

$icoPath = Join-Path $root 'build\windows\icon.ico'
$fs = [System.IO.File]::Create($icoPath)
try {
    $bw = New-Object System.IO.BinaryWriter($fs)
    try {
        # ICONDIR:reserved=0, type=1(图标), count
        $bw.Write([UInt16]0); $bw.Write([UInt16]1); $bw.Write([UInt16]$sizes.Count)
        $offset = 6 + 16 * $sizes.Count
        # 先写 ICONDIRENTRY 占位(偏移在数据写完后回填)
        $entryOffsets = @()
        foreach ($s in $sizes) {
            $entryOffsets += $bw.BaseStream.Position
            $wByte = if ($s -ge 256) { 0 } else { $s }   # 256 以 0 表示
            $bw.Write([Byte]$wByte)          # 宽
            $bw.Write([Byte]$wByte)          # 高
            $bw.Write([Byte]0)               # 调色板颜色数
            $bw.Write([Byte]0)               # 保留
            $bw.Write([UInt16]1)             # 色彩平面数
            $bw.Write([UInt16]32)            # 位深
            $bw.Write([UInt32]$pngs[$s].Length)  # 数据长度
            $bw.Write([UInt32]$offset)       # 数据偏移
            $offset += $pngs[$s].Length
        }
        # 写 PNG 数据(显式 byte[]+偏移+长度 重载,避免 PowerShell 数组参数绑定歧义)
        foreach ($s in $sizes) { $bw.Write([byte[]]$pngs[$s], 0, $pngs[$s].Length) }
        $bw.Flush()
    } finally { $bw.Dispose() }
} finally { $fs.Dispose() }
Write-Host "已生成 $icoPath ($($sizes -join '/'))"

# ---- 3) 校验:重新解析 ICO 头 + 逐个 PNG 回读尺寸 ----
$bytes = [System.IO.File]::ReadAllBytes($icoPath)
$cnt = [BitConverter]::ToUInt16($bytes, 4)
Write-Host "ICO 校验:条目数=$cnt, 文件 $([math]::Round($bytes.Length/1024,1)) KB"
for ($i = 0; $i -lt $cnt; $i++) {
    $e = 6 + $i * 16
    $w = $bytes[$e]; if ($w -eq 0) { $w = 256 }
    $h = $bytes[$e+1]; if ($h -eq 0) { $h = 256 }
    $len = [BitConverter]::ToUInt32($bytes, $e + 8)
    $off = [BitConverter]::ToUInt32($bytes, $e + 12)
    # PNG 签名检查
    $sig = ($bytes[$off..($off+3)] | ForEach-Object { $_.ToString('x2') }) -join ''
    if ($sig -ne '89504e47') { throw "ICO 条目 $i 非 PNG 数据 (sig=$sig)" }
    # 回读 PNG 实际尺寸
    $ms = New-Object System.IO.MemoryStream(,$bytes[$off..($off+$len-1)])
    $img = [System.Drawing.Image]::FromStream($ms)
    try {
        if ($img.Width -ne $w -or $img.Height -ne $h) { throw "ICO 条目 $i 尺寸不符: 头 ${w}x${h} 实际 $($img.Width)x$($img.Height)" }
        Write-Host ("  条目 {0}: {1}x{2} PNG {3} B — OK" -f $i, $w, $h, $len)
    } finally { $img.Dispose(); $ms.Dispose() }
}
Write-Host '图标生成完成。'