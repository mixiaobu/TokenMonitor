# v105r2-matrix.ps1 - v1.0.5 R2 responsive/state matrix baseline orchestrator
# (Agent E, contract S10). Three instances, one state set each:
#   A (9198, normal DB)   : idle / generating / multi / offline  (engine-driven)
#   B (9196, 1M seeded DB): bignumber                             (data-driven)
#   C (9195, empty DB)    : missing                               (data-driven)
# Each run: node scripts/v105r2-matrix.mjs -> shots/v105r2-matrix/<tag>-*.png
# + per-run manifest.json; afterwards all manifests merge into manifest-all.json
# and a summary markdown. ASCII only.
param(
    [int]$PortA = 9198,
    [int]$PortB = 9196,
    [int]$PortC = 9195,
    [string]$InstanceA = "v105r2",
    [string]$InstanceB = "v105r2big",
    [string]$InstanceC = "v105r2miss",
    [string]$Exe = "",
    [string]$EngineUrl = "http://127.0.0.1:9091",
    [string]$OutDir = "",
    [string]$Tag = "r2base",
    [switch]$SkipA,
    [switch]$SkipB,
    [switch]$SkipC
)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }
if ($Exe -eq "") { $Exe = Join-Path $repo "tmp\v105r2\TokenMonitor.exe" }
if ($OutDir -eq "") { $OutDir = Join-Path $repo "shots\v105r2-matrix" }
if (-not [System.IO.Path]::IsPathRooted($OutDir)) { $OutDir = Join-Path $repo $OutDir }
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Force -Path $OutDir | Out-Null }
function Log([string]$m) { Write-Host ("[{0:HH:mm:ss}] {1}" -f (Get-Date), $m) }

function Ensure-Instance([int]$port, [string]$instance) {
    try {
        $h = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/health" -f $port) -TimeoutSec 3
        if ($h.status) { Log ("instance {0} already healthy on {1}" -f $instance, $port); return $true }
    } catch { }
    Log ("starting instance {0} on port {1}" -f $instance, $port)
    $args2 = @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", "scripts\v105-instance.ps1", "-Action", "Start", "-Port", "$port", "-Instance", $instance, "-Exe", $Exe, "-Force")
    $p = Start-Process powershell.exe -ArgumentList $args2 -PassThru -WindowStyle Hidden
    if (-not $p.WaitForExit(150000)) { Log "ERROR: instance start timeout"; try { $p.Kill() } catch { }; return $false }
    $p.Refresh()
    return ($p.ExitCode -eq 0)
}

# ---- A: engine-driven states on the normal instance ----
if (-not $SkipA) {
    Log "=== matrix A (idle/generating/multi/offline) ==="
    if (-not (Ensure-Instance $PortA $InstanceA)) { Log "FATAL: instance A not healthy"; exit 1 }
    $nodeArgs = @("scripts\v105r2-matrix.mjs", "--base-url", "http://127.0.0.1:$PortA", "--engine-url", $EngineUrl,
        "--states", "idle,generating,multi,offline", "--out", $OutDir, "--tag", ($Tag + "-a"))
    $p = Start-Process node -ArgumentList $nodeArgs -PassThru -WindowStyle Hidden -RedirectStandardOutput (Join-Path $OutDir "matrix-a.log") -RedirectStandardError (Join-Path $OutDir "matrix-a.log.err")
    if (-not $p.WaitForExit(3600000)) { Log "ERROR: matrix A timeout"; try { $p.Kill() } catch { } }
    $p.Refresh()
    Log ("matrix A exit={0}" -f $p.ExitCode)
    # the node script writes a FIXED OUT/manifest.json per run -> move it apart
    # immediately or the next run overwrites it.
    if (Test-Path (Join-Path $OutDir "manifest.json")) { Move-Item (Join-Path $OutDir "manifest.json") (Join-Path $OutDir ($Tag + "-a-manifest.json")) -Force }
}

# ---- B: bignumber on a 1M-seeded instance ----
if (-not $SkipB) {
    Log "=== matrix B (bignumber, 1M seeded DB) ==="
    $bigAppdata = Join-Path $repo ("tmp\v105-" + $InstanceB + "-appdata")
    $bigDb = Join-Path $bigAppdata "TokenMonitor\monitor.db"
    if (-not (Test-Path $bigDb)) {
        Log ("seeding 1M rows into {0} (seed-only)" -f $bigDb)
        $env:Path = "C:\Go\bin;" + $env:Path
        $sp = Start-Process C:\Go\bin\go.exe -ArgumentList @("run", "./tests/v105r2-summary", "-rows", "1000000", "-db", $bigDb, "-seed-only") -PassThru -WindowStyle Hidden -RedirectStandardOutput (Join-Path $OutDir "seed-big.log") -RedirectStandardError (Join-Path $OutDir "seed-big.log.err")
        if (-not $sp.WaitForExit(900000)) { Log "ERROR: big seed timeout"; try { $sp.Kill() } catch { } }
        $sp.Refresh()
        Log ("seed-big exit={0} db={1:N1}MB" -f $sp.ExitCode, ((Get-Item $bigDb -ErrorAction SilentlyContinue).Length / 1MB))
    } else {
        Log ("big DB exists: {0} ({1:N1}MB) - reusing" -f $bigDb, ((Get-Item $bigDb).Length / 1MB))
    }
    if (-not (Ensure-Instance $PortB $InstanceB)) { Log "ERROR: instance B not healthy" }
    else {
        $nodeArgs = @("scripts\v105r2-matrix.mjs", "--base-url", "http://127.0.0.1:$PortB", "--engine-url", $EngineUrl,
            "--states", "bignumber", "--out", $OutDir, "--tag", ($Tag + "-b"))
        $p = Start-Process node -ArgumentList $nodeArgs -PassThru -WindowStyle Hidden -RedirectStandardOutput (Join-Path $OutDir "matrix-b.log") -RedirectStandardError (Join-Path $OutDir "matrix-b.log.err")
        if (-not $p.WaitForExit(1800000)) { Log "ERROR: matrix B timeout"; try { $p.Kill() } catch { } }
        $p.Refresh()
        Log ("matrix B exit={0}" -f $p.ExitCode)
        if (Test-Path (Join-Path $OutDir "manifest.json")) { Move-Item (Join-Path $OutDir "manifest.json") (Join-Path $OutDir ($Tag + "-b-manifest.json")) -Force }
        # stop B (keep A/C decisions independent)
        Start-Process powershell.exe -ArgumentList @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", "scripts\v105-instance.ps1", "-Action", "Stop", "-Instance", $InstanceB) -WindowStyle Hidden -Wait | Out-Null
    }
}

# ---- C: missing on an empty instance ----
if (-not $SkipC) {
    Log "=== matrix C (missing, empty DB) ==="
    if (-not (Ensure-Instance $PortC $InstanceC)) { Log "ERROR: instance C not healthy" }
    else {
        $nodeArgs = @("scripts\v105r2-matrix.mjs", "--base-url", "http://127.0.0.1:$PortC", "--engine-url", $EngineUrl,
            "--states", "missing", "--out", $OutDir, "--tag", ($Tag + "-c"))
        $p = Start-Process node -ArgumentList $nodeArgs -PassThru -WindowStyle Hidden -RedirectStandardOutput (Join-Path $OutDir "matrix-c.log") -RedirectStandardError (Join-Path $OutDir "matrix-c.log.err")
        if (-not $p.WaitForExit(1800000)) { Log "ERROR: matrix C timeout"; try { $p.Kill() } catch { } }
        $p.Refresh()
        Log ("matrix C exit={0}" -f $p.ExitCode)
        if (Test-Path (Join-Path $OutDir "manifest.json")) { Move-Item (Join-Path $OutDir "manifest.json") (Join-Path $OutDir ($Tag + "-c-manifest.json")) -Force }
        Start-Process powershell.exe -ArgumentList @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", "scripts\v105-instance.ps1", "-Action", "Stop", "-Instance", $InstanceC) -WindowStyle Hidden -Wait | Out-Null
    }
}

# ---- merge manifests ----
Log "=== merging manifests ==="
$all = [ordered]@{ generated_at = (Get-Date).ToString("s"); tag = $Tag; runs = @(); entries = @(); summary = $null }
# NOTE: each element parenthesized - `@($Tag + "-a", $Tag + "-b")` collapses to
# ONE space-joined string (comma binds looser than +), which silently merged 0.
foreach ($t in @(($Tag + "-a"), ($Tag + "-b"), ($Tag + "-c"))) {
    $mf = Join-Path $OutDir ($t + "-manifest.json")
    if (Test-Path $mf) {
        try {
            $j = Get-Content $mf -Raw -Encoding UTF8 | ConvertFrom-Json
            $all.runs += [ordered]@{ tag = $t; entries = @($j.entries).Count; summary = $j.summary }
            foreach ($e in $j.entries) { $all.entries += $e }
        } catch { Log ("manifest merge failed for {0}: {1}" -f $t, $_.Exception.Message) }
    }
}
$entries = $all.entries
$all.summary = [ordered]@{
    total = @($entries).Count
    overflow = @($entries | Where-Object { $_.overflowX -gt 0 }).Count
    # null-safe: PS 5.1 @($null).Count == 1 would count entries with a MISSING
    # wrappedGroups field (goto-error entries) as wrapped (phase-1 "26" quirk)
    wrapped = @($entries | Where-Object { @($_.wrappedGroups | Where-Object { $null -ne $_ }).Count -gt 0 }).Count
    smallControls = @($entries | Where-Object { $_.controlCount -gt 0 }).Count
    clipped = @($entries | Where-Object { $_.clippedXCount -gt 0 }).Count
    errors = @($entries | Where-Object { $_.error }).Count
}
($all | ConvertTo-Json -Depth 8) | Out-File (Join-Path $OutDir "manifest-all.json") -Encoding utf8

$lines = @()
$lines += "# v1.0.5 R2 responsive/state matrix baseline (Agent E)"
$lines += ""
$lines += ("Generated: {0}  tag: {1}" -f (Get-Date).ToString("s"), $Tag)
$lines += ""
$lines += ("Total entries: {0}; overflowX>0: {1}; wrapped groups: {2}; controls<28px entries: {3}; clippedX entries: {4}; errors: {5}" -f `
    $all.summary.total, $all.summary.overflow, $all.summary.wrapped, $all.summary.smallControls, $all.summary.clipped, $all.summary.errors)
$lines += ""
$lines += "## Overflow entries"
foreach ($e in ($entries | Where-Object { $_.overflowX -gt 0 })) { $lines += ("- {0}/{1}/{2}/{3}: +{4}px" -f $e.vp, $e.page, $e.theme, $e.state, $e.overflowX) }
$lines += ""
$lines += "## Wrapped button groups"
foreach ($e in ($entries | Where-Object { @($_.wrappedGroups).Count -gt 0 })) {
    $lines += ("- {0}/{1}/{2}/{3}: {4}" -f $e.vp, $e.page, $e.theme, $e.state, $e.wrappedGroups.Count)
}
$lines += ""
$lines += "## Small controls (<28px) samples"
foreach ($e in ($entries | Where-Object { $_.controlCount -gt 0 } | Select-Object -First 30)) {
    $lines += ("- {0}/{1}/{2}/{3}: {4} controls, minH={5}" -f $e.vp, $e.page, $e.theme, $e.state, $e.controlCount, $e.minControlH)
}
$lines | Out-File (Join-Path $OutDir "matrix-report.md") -Encoding utf8
Log ("merged: manifest-all.json + matrix-report.md; total={0}" -f $all.summary.total)
exit 0
