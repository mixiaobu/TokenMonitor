# v105r2-zip-build.ps1 - stage + pack the v1.0.5 R2 stage-2 screenshot ZIP
# (Agent E). Contents:
#   - 16 named deliver shots (pc-/phone- x 4 pages x light/dark, after re-shoot)
#   - 8 extras (settings fullPage x2, generating, usage detail, GPU details,
#     tooltip, tray menu)
#   - 6 representative native Wails window shots (after)
#   - manifest.json (before dirs + after-vs-before diff summary)
# ASCII only. Usage:
#   powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v105r2-zip-build.ps1
param(
    [string]$DeliverDir = "shots\v105r2-deliver-after",
    [string]$NativeDir = "shots\v105r2-native-after",
    [string]$BeforeDeliver = "shots\v105-deliver",
    [string]$BeforeMatrix = "shots\v105r2-matrix",
    [string]$AfterMatrix = "shots\v105r2-matrix-after",
    [string]$ZipPath = "C:\Users\mixiaobu\Downloads\TokenMonitor-v1.0.5r2-screenshots.zip",
    [string]$Staging = "tmp\v105r2-zip-staging"
)
$ErrorActionPreference = "Stop"
$repo = Split-Path -Parent $PSScriptRoot
function Full([string]$p) { if ([System.IO.Path]::IsPathRooted($p)) { $p } else { Join-Path $repo $p } }
$DeliverDir = Full $DeliverDir; $NativeDir = Full $NativeDir; $BeforeDeliver = Full $BeforeDeliver
$BeforeMatrix = Full $BeforeMatrix; $AfterMatrix = Full $AfterMatrix
$ZipPath = if ([System.IO.Path]::IsPathRooted($ZipPath)) { $ZipPath } else { Join-Path $repo $ZipPath }
$Staging = Full $Staging
$folder = "TokenMonitor-v1.0.5r2-screenshots"
$root = Join-Path $Staging $folder
if (Test-Path $Staging) { Remove-Item $Staging -Recurse -Force }
New-Item -ItemType Directory -Force -Path $root | Out-Null

$missing = @()
function Copy-Shot([string]$src, [string]$dst, [string]$group) {
    if (-not (Test-Path $src)) { $script:missing += "$group : $src"; return }
    Copy-Item $src (Join-Path $root $dst) -Force
    $script:copied += [pscustomobject]@{ file = $dst; group = $group; source = $src }
}
$script:missing = @(); $script:copied = @()

# ---- 16 named (after re-shoot) ----
foreach ($vp in @("pc", "phone")) {
    foreach ($pg in @("overview", "usage", "system", "settings")) {
        foreach ($th in @("light", "dark")) {
            Copy-Shot (Join-Path $DeliverDir "$vp-$pg-$th.png") "$vp-$pg-$th.png" "named16"
        }
    }
}
# ---- 8 extras ----
$extras = @(
    @{ f = "pc-settings-full-light.png"; d = "settings full page (pc, light)" },
    @{ f = "phone-settings-full-light.png"; d = "settings full page (phone, light)" },
    @{ f = "pc-overview-generating-light.png"; d = "overview during real engine generation" },
    @{ f = "pc-usage-detail-light.png"; d = "usage detail with data (fullPage)" },
    @{ f = "pc-system-gpu-details-light.png"; d = "system GPU details expanded" },
    @{ f = "pc-system-tooltip-light.png"; d = "chart tooltip (semantic % formatter)" },
    @{ f = "tray-menu.png"; d = "tray menu (message injection)" }
)
foreach ($e in $extras) { Copy-Shot (Join-Path $DeliverDir $e.f) $e.f "extra" }
# ---- 6 native representatives ----
$nativePick = @(
    "native-overview-light-1280x860.png",
    "native-overview-dark-1280x860.png",
    "native-usage-light-1280x860.png",
    "native-system-light-1280x860.png",
    "native-settings-light-1280x860.png",
    "native-overview-light-400x860.png"
)
foreach ($n in $nativePick) { Copy-Shot (Join-Path $NativeDir $n) $n "native" }

# ---- diff summary from matrix manifests ----
$diff = $null
try {
    $bm = Get-Content (Join-Path $BeforeMatrix "manifest-all.json") -Raw -Encoding UTF8 | ConvertFrom-Json
    $am = Get-Content (Join-Path $AfterMatrix "manifest-all.json") -Raw -Encoding UTF8 | ConvertFrom-Json
    # NOTE: wrapped count must be null-safe - PS 5.1 @($null).Count == 1, so a
    # bare @($_.wrappedGroups).Count counts entries with a MISSING wrappedGroups
    # field (goto-error entries) as wrapped (the phase-1 "26" quirk). Filter
    # nulls explicitly: undefined field -> empty pipeline -> 0.
    $sumOf = {
        param($m)
        @{
            total       = @($m.entries).Count
            overflow    = @($m.entries | Where-Object { $_.overflowX -gt 0 }).Count
            wrapped     = @($m.entries | Where-Object { @($_.wrappedGroups | Where-Object { $null -ne $_ }).Count -gt 0 }).Count
            smallCtl    = @($m.entries | Where-Object { $_.controlCount -gt 0 }).Count
            clipped     = @($m.entries | Where-Object { $_.clippedXCount -gt 0 }).Count
            errors      = @($m.entries | Where-Object { $_.error }).Count
        }
    }
    $diff = [ordered]@{ before = (& $sumOf $bm); after = (& $sumOf $am) }
} catch { Write-Host ("diff summary unavailable: " + $_.Exception.Message) }

# ---- manifest.json ----
$exeInfo = $null
try {
    $exe = Join-Path $repo "tmp\v105r2-after\TokenMonitor.exe"
    $fi = Get-Item $exe
    $exeInfo = [ordered]@{ path = $exe; built_at = $fi.LastWriteTime.ToString("s"); size_mb = [math]::Round($fi.Length / 1MB, 1) }
} catch { }
$dms = $null
try {
    $dmp = Join-Path $DeliverDir "deliver-manifest.json"
    if (Test-Path $dmp) { $dms = (Get-Content $dmp -Raw -Encoding UTF8 | ConvertFrom-Json).notes }
} catch { }
$manifest = [ordered]@{
    generated_at = (Get-Date).ToString("s")
    product      = "TokenMonitor v1.0.5 R2 (stage-2 post-integration)"
    build        = $exeInfo
    named16      = "pc-/phone- x overview/usage/system/settings x light/dark - AFTER re-shoot (new EXE, all 5-agent changes + completeness-toggle min-height 28px fix)"
    extras       = ($extras | ForEach-Object { $_.d })
    native       = "6 representative native Wails window shots (AFTER, real Win32 window, CopyFromScreen)"
    before = [ordered]@{
        deliver_dir = $BeforeDeliver
        matrix_dir  = $BeforeMatrix
        note        = "round-1 final deliver set (23 files) + R2 baseline matrix (432 entries, 2 goto-timeout errors, 72 small-control entries)"
    }
    after = [ordered]@{
        deliver_dir = $DeliverDir
        native_dir  = $NativeDir
        matrix_dir  = $AfterMatrix
    }
    matrix_diff_summary = $diff
    deliver_notes       = $dms
    files = ($script:copied | ForEach-Object { [ordered]@{ file = $_.file; group = $_.group; source = $_.source } })
    missing = $script:missing
}
($manifest | ConvertTo-Json -Depth 8) | Out-File (Join-Path $root "manifest.json") -Encoding utf8

# ---- pack ----
if (Test-Path $ZipPath) { Remove-Item $ZipPath -Force }
$zipDir = Split-Path -Parent $ZipPath
if (-not (Test-Path $zipDir)) { New-Item -ItemType Directory -Force -Path $zipDir | Out-Null }
Compress-Archive -Path $root -DestinationPath $ZipPath -CompressionLevel Optimal
$zipItem = Get-Item $ZipPath
Write-Host ("ZIP: " + $ZipPath + (" ({0:N1} MB)" -f ($zipItem.Length / 1MB)))
Add-Type -AssemblyName System.IO.Compression.FileSystem
$zip = [System.IO.Compression.ZipFile]::OpenRead($ZipPath)
Write-Host ("entries: " + $zip.Entries.Count)
$zip.Dispose()
Write-Host ("copied: " + $script:copied.Count + " missing: " + $script:missing.Count)
if ($script:missing.Count) { $script:missing | ForEach-Object { Write-Host ("MISSING " + $_) } }
exit 0