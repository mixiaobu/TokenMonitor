# scripts/v106-bench.ps1 - v1.0.6 benchmark matrix orchestrator (Agent C).
#
# Runs the v106-bench harness across the scale/dist/load plan and aggregates
# per-run JSON reports into one index file.
#
#   v105: harness is copied into git worktree tmp/v105-worktree (@c3be8c3)
#         and built there -> baseline against v1.0.5 code.
#   v106: harness is built from the main tree -> after-integration run.
#
# Usage:
#   powershell -ExecutionPolicy Bypass -File scripts\v106-bench.ps1 -Version v105
#   powershell -ExecutionPolicy Bypass -File scripts\v106-bench.ps1 -Version v106 -Commit <sha>
#
# ASCII only (PS 5.1 console garbles CJK in scripts).

param(
    [Parameter(Mandatory = $true)]
    [ValidateSet('v105', 'v106')]
    [string]$Version,

    [string]$Commit = '',

    [switch]$SkipBuild,

    # Re-run even when the output JSON already exists (default: resume-safe,
    # completed runs are skipped so an interrupted matrix can continue).
    [switch]$Force,

    # Fixed seeding anchor (RFC3339). Pin this to the baseline invocation's
    # anchor when re-running for another version -> identical dataset across
    # versions (same RNG seed + same anchor day/placement).
    [string]$Anchor = '',

    # Minimum load window seconds for loaded runs (SSE heartbeats / write
    # pressure need >= 15s; v1.0.6 cells finish in seconds without this).
    [double]$MinWindow = 0,

    # Only run tags containing this substring (debug/quick reruns).
    [string]$Only = ''
)

# PS 5.1: native stderr merged via 2>&1 becomes ErrorRecords; with EAP=Stop
# the first stderr line from a panicking harness would abort the script and
# lose buffered stdout. Stay Continue and gate on $LASTEXITCODE explicitly.
$ErrorActionPreference = 'Continue'
$RepoRoot = Split-Path $PSScriptRoot -Parent
$env:Path = 'C:\Go\bin;' + $env:Path

if ($Version -eq 'v105') {
    $Worktree = Join-Path $RepoRoot 'tmp\v105-worktree'
    if (-not (Test-Path (Join-Path $Worktree 'go.mod'))) {
        throw "worktree missing: $Worktree (create: git worktree add tmp/v105-worktree c3be8c3)"
    }
    $Exe = Join-Path $RepoRoot 'tmp\v106-bench-v105.exe'
    $BuildCwd = $Worktree
    $VersionLabel = 'v1.0.5'
    $OutIndex = Join-Path $RepoRoot 'shots\v106-baseline-v105.json'
} else {
    $Exe = Join-Path $RepoRoot 'tmp\v106-bench-v106.exe'
    $BuildCwd = $RepoRoot
    $VersionLabel = 'v1.0.6'
    $OutIndex = Join-Path $RepoRoot 'shots\v106-after.json'
}

if (-not $SkipBuild) {
    Write-Host "building harness ($Version) in $BuildCwd"
    if ($Version -eq 'v105') {
        $Src = Join-Path $RepoRoot 'tests\v106-bench'
        $Dst = Join-Path $Worktree 'tests\v106-bench'
        New-Item -ItemType Directory -Force -Path $Dst | Out-Null
        Copy-Item (Join-Path $Src '*') $Dst -Recurse -Force
    }
    Push-Location $BuildCwd
    try {
        & go build -o $Exe ./tests/v106-bench
        if ($LASTEXITCODE -ne 0) { throw "harness build failed ($Version)" }
    } finally {
        Pop-Location
    }
}
if (-not (Test-Path $Exe)) { throw "harness exe missing: $Exe" }

# Anchor for the whole invocation: every run seeds/restores the same dataset
# (same RNG seed + same anchor). Pin -Anchor across version invocations for
# strict cross-version dataset identity.
if ($Anchor -eq '') {
    $Anchor = (Get-Date).ToString('yyyy-MM-ddTHH:mm:sszzz')
}
Write-Host "anchor: $Anchor"

$RunsDir = Join-Path $RepoRoot 'shots\v106-runs'
$TmpDir = Join-Path $RepoRoot 'tmp\v106-bench'
New-Item -ItemType Directory -Force -Path $RunsDir | Out-Null
New-Item -ItemType Directory -Force -Path $TmpDir | Out-Null

# Run plan: rows, dist, load, profile.
#   1M uniform : quiet+clients3 full matrix; collect/clients1/clients5/full key set
#   100k uniform: quiet+clients3 full matrix; clients5 key set
#   10k uniform : quiet full matrix
#   100k x 5 extra distributions: quiet full matrix
$Plan = @(
    @{ Rows = 1000000; Dist = 'uniform';    Load = 'quiet';    Profile = 'core' },
    @{ Rows = 1000000; Dist = 'uniform';    Load = 'clients3'; Profile = 'core' },
    @{ Rows = 1000000; Dist = 'uniform';    Load = 'collect';  Profile = 'key'  },
    @{ Rows = 1000000; Dist = 'uniform';    Load = 'clients1'; Profile = 'key'  },
    @{ Rows = 1000000; Dist = 'uniform';    Load = 'clients5'; Profile = 'key'  },
    @{ Rows = 1000000; Dist = 'uniform';    Load = 'full';     Profile = 'key'  },
    @{ Rows = 100000;  Dist = 'uniform';    Load = 'quiet';    Profile = 'core' },
    @{ Rows = 100000;  Dist = 'uniform';    Load = 'clients3'; Profile = 'core' },
    @{ Rows = 100000;  Dist = 'uniform';    Load = 'clients5'; Profile = 'key'  },
    @{ Rows = 10000;   Dist = 'uniform';    Load = 'quiet';    Profile = 'core' },
    @{ Rows = 100000;  Dist = 'recent';     Load = 'quiet';    Profile = 'core' },
    @{ Rows = 100000;  Dist = 'burst';      Load = 'quiet';    Profile = 'core' },
    @{ Rows = 100000;  Dist = 'highcache';  Load = 'quiet';    Profile = 'core' },
    @{ Rows = 100000;  Dist = 'multimodel'; Load = 'quiet';    Profile = 'core' },
    @{ Rows = 100000;  Dist = 'mixed';      Load = 'quiet';    Profile = 'core' }
)

$TagPrefix = if ($Version -eq 'v105') { 'v105' } else { 'v106' }
$Failed = @()
$ProgressLog = Join-Path $RunsDir 'orchestrator-progress.log'
function Write-ProgressLine([string]$Text) {
    $line = "[{0}] {1}" -f (Get-Date -Format 'HH:mm:ss'), $Text
    Add-Content -Path $ProgressLog -Value $line -Encoding ASCII
    Write-Host $line
}

# ---- tree state (bench discipline: record before runs) ----
$Head = (git -C $RepoRoot rev-parse HEAD).Trim()
$Dirty = (git -C $RepoRoot status --porcelain | Measure-Object).Count
$Meta = [ordered]@{
    version    = $Version
    head       = $Head
    dirty      = $Dirty
    anchor     = $Anchor
    built_at   = (Get-Date).ToString('yyyy-MM-ddTHH:mm:sszzz')
    commit_arg = $Commit
}
$Meta['exe_sha256'] = (Get-FileHash $Exe -Algorithm SHA256).Hash
$MetaPath = Join-Path $RunsDir "meta-$TagPrefix.json"
$Meta | ConvertTo-Json | Set-Content -Path $MetaPath -Encoding ASCII
Write-ProgressLine "tree: HEAD=$Head dirty=$Dirty anchor=$Anchor"
Write-ProgressLine "meta written: $MetaPath (exe sha=$($Meta.exe_sha256.Substring(0,16))...)"

# Invoke-Harness: Start-Process with DIRECT file redirection (no PS pipeline
# buffering -> no lost lines on kill) + exit code via -PassThru. Success is
# gated on the output JSON existing (ExitCode can be null on some paths).
function Invoke-Harness {
    param([string[]]$Arguments, [string]$LogPath, [string]$OutJson)
    $errPath = [System.IO.Path]::ChangeExtension($LogPath, '.err.log')
    $proc = Start-Process -FilePath $Exe -ArgumentList $Arguments `
        -WorkingDirectory $BuildCwd -WindowStyle Hidden -PassThru `
        -RedirectStandardOutput $LogPath -RedirectStandardError $errPath
    $proc.WaitForExit()
    $code = $proc.ExitCode
    $jsonOK = (Test-Path $OutJson)
    return [pscustomobject]@{ ExitCode = $code; JsonOK = $jsonOK }
}

foreach ($entry in $Plan) {
    $rows = $entry.Rows
    $dist = $entry.Dist
    $load = $entry.Load
    $profile = $entry.Profile
    $tag = "$TagPrefix-$rows-$dist-$load"
    if ($Only -ne '' -and $tag -notlike "*$Only*") { continue }
    $OutJson = Join-Path $RunsDir "$tag.json"
    if ((Test-Path $OutJson) -and -not $Force) {
        Write-ProgressLine "[$tag] SKIP (json exists; -Force to rerun)"
        continue
    }

    # Pristine copy per (rows, dist) family: seed once, snapshot once, every
    # run restores from it -> identical dataset across runs of the family.
    $Pristine = Join-Path $TmpDir "pristine-$rows-$dist.db"
    $SeedDir = Join-Path $TmpDir "seed-$rows-$dist"
    if (-not (Test-Path $Pristine)) {
        Write-ProgressLine "[$tag] preparing pristine db (seed + snapshot)"
        $res = Invoke-Harness -Arguments @('-rows', "$rows", '-dist', $dist, '-anchor', $Anchor,
            '-dir', $SeedDir, '-make-pristine', $Pristine) `
            -LogPath (Join-Path $RunsDir "$tag.pristine.log") -OutJson ''
        if (-not (Test-Path $Pristine)) { throw "pristine prep failed for $rows/$dist" }
        $pristineSha = (Get-FileHash $Pristine -Algorithm SHA256).Hash
        Write-ProgressLine "[$tag] pristine sha256=$pristineSha size=$((Get-Item $Pristine).Length)"
    }

    $RunDir = Join-Path $TmpDir "runs\$tag"
    $LogPath = Join-Path $RunsDir "$tag.log"
    Write-ProgressLine "[$tag] running (dir=$RunDir)"
    $harnessArgs = @('-rows', "$rows", '-dist', $dist, '-load', $load,
        '-profile', $profile, '-anchor', $Anchor, '-pristine', $Pristine, '-dir', $RunDir,
        '-tag', $tag, '-version', $VersionLabel, '-commit', $Commit, '-out', $OutJson)
    if ($MinWindow -gt 0 -and $load -ne 'quiet') {
        $harnessArgs += @('-min-window', "$MinWindow")
    }
    $res = Invoke-Harness -Arguments $harnessArgs -LogPath $LogPath -OutJson $OutJson
    if (-not $res.JsonOK) {
        Write-ProgressLine "[$tag] FAILED (exit=$($res.ExitCode), no json)"
        $Failed += $tag
    } else {
        Write-ProgressLine "[$tag] done (exit=$($res.ExitCode))"
    }
}

if ($Failed.Count -gt 0) {
    Write-ProgressLine "FAILED runs: $($Failed -join ', ')"
}

# Aggregate all runs of this version into the index JSON.
Write-ProgressLine "aggregating -> $OutIndex"
Push-Location $RepoRoot
try {
    & go run ./tests/v106-aggregate -in $RunsDir -prefix "$TagPrefix-" -out $OutIndex `
        -version $VersionLabel -commit $Commit
    if ($LASTEXITCODE -ne 0) { throw "aggregate failed" }
} finally {
    Pop-Location
}

if ($Failed.Count -gt 0) { exit 1 }
exit 0
