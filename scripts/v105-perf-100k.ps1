# v105-perf-100k.ps1 - v1.0.5 contract Sec6/Sec12 (Agent F): 100k-request
# performance harness wrapper.
#
# Runs tests/v105-perf100k (go run): seeds N request_log rows (default 100k,
# 40% today / 60% over the previous 29 days, fixed RNG seed) + 30 days of
# channel-A daily rows, then measures tray/overview/usage DB paths + HTTP
# end-to-end: P50/P95/max latency, allocs/op, CPU ms/op, statements/op.
#
# Before/after comparison workflow:
#   1. baseline (v1.0.4 code):  -Tag v104-baseline
#   2. integrated (v1.0.5):     -Tag v105-after
#   3. diff the two JSON reports under shots\v105-verify\
# The harness code itself does not change between runs - only the code under
# measurement (storage/query paths) does.
#
# Usage (repo root, PS 5.1):
#   powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v105-perf-100k.ps1 -Tag v104-baseline
#   powershell.exe ... -File scripts\v105-perf-100k.ps1 -Tag v105-after -Iters 200
#   reuse a seeded DB without re-seeding:
#   powershell.exe ... -File scripts\v105-perf-100k.ps1 -Tag quick -ReuseDb
#
# Options:
#   -Rows N        request_log rows to seed (default 100000)
#   -Iters N       measurement iterations per path (default 100)
#   -Tag TEXT      report tag (default run-<timestamp>)
#   -Out FILE      JSON report path (default shots\v105-verify\perf-100k-<tag>.json)
#   -NoHttp        skip HTTP end-to-end paths (DB-only)
#   -ReuseDb       skip seeding; measure the existing -DbPath file as-is
#   -DbPath FILE   database file (default tmp\v105-perf100k\monitor.db; created
#                  or re-seeded unless -ReuseDb)
#
# Exit code: harness exit code (0 = ok). Console log kept beside the JSON.
# ASCII only.

param(
    [int]$Rows = 100000,
    [int]$Iters = 100,
    [string]$Tag = "",
    [string]$Out = "",
    [switch]$NoHttp,
    [switch]$ReuseDb,
    [string]$DbPath = ""
)

$ErrorActionPreference = "Stop"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }

$cmd = Get-Command go -ErrorAction SilentlyContinue
if ($cmd) {
    $goExe = $cmd.Source
} elseif (Test-Path "C:\Go\bin\go.exe") {
    $goExe = "C:\Go\bin\go.exe"
} else {
    Write-Host "ERROR: go not found on PATH"
    exit 2
}

if ($Tag -eq "") {
    $Tag = "run-" + (Get-Date -Format "yyyyMMdd-HHmmss")
}
if ($DbPath -eq "") {
    $DbPath = Join-Path $repo "tmp\v105-perf100k\monitor.db"
}
if ($Out -eq "") {
    $Out = Join-Path $repo ("shots\v105-verify\perf-100k-" + $Tag + ".json")
}

$dbDir = Split-Path -Parent $DbPath
if (-not (Test-Path $dbDir)) { New-Item -ItemType Directory -Force -Path $dbDir | Out-Null }
$outDir = Split-Path -Parent $Out
if (-not (Test-Path $outDir)) { New-Item -ItemType Directory -Force -Path $outDir | Out-Null }
$log = Join-Path $outDir ("perf-100k-" + $Tag + ".log")

Set-Location $repo

$argList = @(
    "run", "./tests/v105-perf100k",
    "-rows", [string]$Rows,
    "-iters", [string]$Iters,
    "-db", $DbPath,
    "-tag", $Tag,
    "-out", $Out
)
if ($NoHttp) { $argList += "-no-http" }
if ($ReuseDb) { $argList += "-fresh=false" }

Write-Host "== v105-perf-100k harness =="
Write-Host "go:     $goExe"
Write-Host "rows:   $Rows   iters: $Iters   tag: $Tag"
Write-Host "db:     $DbPath ($(if ($ReuseDb) { 'REUSE (no re-seed)' } else { 'fresh seed' }))"
Write-Host "out:    $Out"
Write-Host "log:    $log"
Write-Host ""

# PS 5.1 turns native-command stderr into terminating errors under
# ErrorActionPreference=Stop; the harness writes benign warnings to stderr
# (e.g. -fresh=false), so relax it around the invocation. Also decode go's
# UTF-8 stdout as UTF-8 regardless of the host OEM code page.
[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
$prevEap = $ErrorActionPreference
$ErrorActionPreference = "Continue"
& $goExe $argList 2>&1 | Tee-Object -FilePath $log
$code = $LASTEXITCODE
$ErrorActionPreference = $prevEap

Write-Host ""
if ($code -eq 0) {
    Write-Host "RESULT: OK - report at $Out"
    Write-Host "Compare runs: diff the two JSON 'paths' arrays (p50_ms / allocs_per_op_kb / cpu_ms_per_op / queries_per_op)."
} else {
    Write-Host "RESULT: FAIL (exit $code) - see $log"
}
exit $code