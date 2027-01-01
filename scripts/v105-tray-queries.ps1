# v105-tray-queries.ps1 - v1.0.5 contract Sec6/Sec12 (Agent F): tray refresh
# zero-DB-query verification wrapper.
#
# Runs internal/app/v105_tray_queries_test.go: real Win32 tray + DB-backed
# collector (Basalt-equivalent query shape) + TodayCache wired like app.go.
# Drives Desktop.updateTooltip 100x and reports per-phase DB statement deltas:
#   baseline  hub.Snapshot() alone          (expect 0: hub-level cached snapshot)
#   A-phase   tray refresh hot path         (MUST be 0 per contract Sec6)
#   B-phase   hub.Snapshot()+hub.Today()    (v1.0.4 tray cost ceiling, ~2/refresh)
#   C-phase   Invalidate -> lazy refresh    (first refresh > baseline, then 0)
#
# Pre-Sec6 code fails phase A with ~2 statements/refresh (expected red = baseline
# evidence). Post-Sec6 it must pass.
#
# Usage (repo root, PS 5.1):
#   powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v105-tray-queries.ps1
#   powershell.exe ... -File scripts\v105-tray-queries.ps1 -OutFile shots\v105-verify\tray-after.json
#
# Exit code: go test exit code (0 = pass). Log always kept at
# shots\v105-verify\tray-queries.log. ASCII only.

param(
    [string]$GoExe = "",
    [string]$OutFile = ""
)

$ErrorActionPreference = "Stop"
# Decode native-command (go test) stdout as UTF-8 regardless of the host's OEM
# code page, and write the log as UTF-8, so the CJK phase markers below survive
# into shots\v105-verify\tray-queries.log and can be matched/parsed.
[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
$OutputEncoding = New-Object System.Text.UTF8Encoding($false)
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }

if ($GoExe -eq "") {
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if ($cmd) {
        $GoExe = $cmd.Source
    } elseif (Test-Path "C:\Go\bin\go.exe") {
        $GoExe = "C:\Go\bin\go.exe"
    } else {
        Write-Host "ERROR: go not found on PATH; pass -GoExe <path to go.exe>"
        exit 2
    }
}

Set-Location $repo
$logDir = Join-Path $repo "shots\v105-verify"
if (-not (Test-Path $logDir)) { New-Item -ItemType Directory -Force -Path $logDir | Out-Null }
$log = Join-Path $logDir "tray-queries.log"

Write-Host "== v105 tray zero-DB verification =="
Write-Host "go: $GoExe"
Write-Host "test: ./internal/app -run TestV105TrayRefreshZeroDBQueries"
Write-Host ""

# PS 5.1 turns native-command stderr into terminating errors under
# ErrorActionPreference=Stop; go test writes FAIL lines to stderr on failure,
# so relax it around the invocation (the parse + exit code below must still run).
$prevEap = $ErrorActionPreference
$ErrorActionPreference = "Continue"
& $GoExe test -count=1 -run TestV105TrayRefreshZeroDBQueries -v ./internal/app/ 2>&1 |
    ForEach-Object { [string]$_ } |
    Tee-Object -Variable testOut |
    Out-Null
$code = $LASTEXITCODE
$ErrorActionPreference = $prevEap

# Write the log as UTF-8 (no BOM): Tee-Object's PS 5.1 default is UTF-16,
# which is fine for Select-String but hostile to diff tools and editors.
[System.IO.File]::WriteAllLines($log, $testOut, (New-Object System.Text.UTF8Encoding($false)))
$testOut | ForEach-Object { Write-Host $_ }

Write-Host ""
Write-Host "== phase summary (parsed from $log) =="
# This file stays pure ASCII (PS 5.1 parses non-BOM .ps1 as ANSI), so the CJK
# phase markers are built from char codes: xiang=U+76F8, ji=U+57FA, xian=U+7EBF.
$pXiang = [char]0x76F8
$pJiXian = [string][char]0x57FA + [char]0x7EBF
$phaseLines = Select-String -Path $log -Pattern ("A$pXiang|B$pXiang|C$pXiang|$pJiXian")
foreach ($line in $phaseLines) {
    # strip the file:line prefix go test adds, keep the message
    $msg = $line.Line
    $idx = $msg.IndexOf(".go:")
    if ($idx -ge 0) {
        $colon = $msg.IndexOf(":", $idx + 4)
        if ($colon -ge 0) { $msg = $msg.Substring($colon + 1).Trim() }
    }
    Write-Host ("  " + $msg)
}

if ($code -eq 0) {
    Write-Host ""
    Write-Host "RESULT: PASS (A-phase zero DB confirmed)"
} else {
    Write-Host ""
    Write-Host "RESULT: FAIL (exit $code) - see phase diagnostics above; pre-Sec6 baseline expects ~2 stmt/refresh in A-phase"
}

if ($OutFile -ne "") {
    $outAbs = $OutFile
    if (-not [System.IO.Path]::IsPathRooted($outAbs)) { $outAbs = Join-Path $repo $OutFile }
    Copy-Item $log $outAbs -Force
    Write-Host "log copied to: $outAbs"
}

exit $code