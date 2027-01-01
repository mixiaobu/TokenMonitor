# v105r2-e2e-chain.ps1 - stage-2 e2e regression chain (Agent E, task 8).
# Runs, in order, against the stage-2 instance stack:
#   1. phase6-e2e.mjs   (instance 9197, alt-port 9293, cycles=10, no browser)
#   2. tests/e2e-phase6-api.js (MONITOR_BASE=9197; B6 hot-port 9197->9192->9191)
#   3. v103-live-acceptance.mjs (self-contained dom-server infra; wails mode
#      go-builds the current tree - needs C:\Go\bin on PATH)
# Prereq: port 9192 FREE (e2e-api B6 target) - stop stale v105r2stab first.
# Logs land in shots/v105r2-stability-after/. ASCII only.
param(
    [string]$OutDir = "shots\v105r2-stability-after",
    [int]$Port = 9197
)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }
if (-not [System.IO.Path]::IsPathRooted($OutDir)) { $OutDir = Join-Path $repo $OutDir }
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Force -Path $OutDir | Out-Null }
function Log([string]$m) { Write-Host ("[{0:HH:mm:ss}] {1}" -f (Get-Date), $m) }

# ---- prereq: 9192 free ----
$lis92 = Get-NetTCPConnection -LocalPort 9192 -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
if ($lis92) {
    Log ("port 9192 held by pid " + $lis92.OwningProcess + " - stopping that instance (v105r2stab)")
    $pf = Join-Path $repo "tmp\v105-v105r2stab-appdata\instance.pid"
    if ((Test-Path $pf) -and ((Get-Content $pf -Raw).Trim() -eq [string]$lis92.OwningProcess)) {
        Start-Process powershell.exe -ArgumentList @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", "scripts\v105-instance.ps1", "-Action", "Stop", "-Instance", "v105r2stab") -WindowStyle Hidden -Wait | Out-Null
    } else {
        Stop-Process -Id ([int]$lis92.OwningProcess) -Force -ErrorAction SilentlyContinue
    }
    Start-Sleep -Milliseconds 800
}

$env:Path = "C:\Go\bin;C:\Users\mixiaobu\go\bin;" + $env:Path

# ---- 1. phase6-e2e ----
Log "=== phase6-e2e (cycles=10, browser=disabled) ==="
$p = Start-Process node -ArgumentList @("scripts\phase6-e2e.mjs", "--base-url", "http://127.0.0.1:$Port", "--alt-port", "9293", "--cycles", "10", "--no-browser") -PassThru -WindowStyle Hidden -RedirectStandardOutput (Join-Path $OutDir "phase6-e2e-after.log") -RedirectStandardError (Join-Path $OutDir "phase6-e2e-after.log.err")
if (-not $p.WaitForExit(900000)) { Log "phase6-e2e TIMEOUT"; try { $p.Kill() } catch { } }
$p.Refresh()
Log ("phase6-e2e exit=" + $p.ExitCode)

# ---- 2. e2e-phase6-api ----
Log "=== e2e-phase6-api (MONITOR_BASE=$Port) ==="
$env:MONITOR_BASE = "http://127.0.0.1:$Port"
$p = Start-Process node -ArgumentList @("tests\e2e-phase6-api.js") -PassThru -WindowStyle Hidden -RedirectStandardOutput (Join-Path $OutDir "e2e-api-after.log") -RedirectStandardError (Join-Path $OutDir "e2e-api-after.log.err")
if (-not $p.WaitForExit(900000)) { Log "e2e-api TIMEOUT"; try { $p.Kill() } catch { } }
$p.Refresh()
Log ("e2e-api exit=" + $p.ExitCode)

# ---- 3. v103 live acceptance (full route) ----
Log "=== v103-live-acceptance (full route) ==="
$p = Start-Process node -ArgumentList @("scripts\v103-live-acceptance.mjs") -PassThru -WindowStyle Hidden -RedirectStandardOutput (Join-Path $OutDir "v103-after.log") -RedirectStandardError (Join-Path $OutDir "v103-after.log.err")
if (-not $p.WaitForExit(1500000)) { Log "v103 TIMEOUT"; try { $p.Kill() } catch { } }
$p.Refresh()
Log ("v103 exit=" + $p.ExitCode)

Log "=== chain done; verdicts ==="
$f6 = Join-Path $OutDir "phase6-e2e-after.log"
if (Test-Path $f6) {
    $sum = @(Get-Content $f6 | Where-Object { $_ -match '^(PASS|FAIL|PARTIAL|SKIP)\s+S\d+' })
    Log ("phase6-e2e summary lines: " + $sum.Count + "; FAIL=" + @($sum | Where-Object { $_ -match '^FAIL' }).Count)
}
$fa = Join-Path $OutDir "e2e-api-after.log"
if (Test-Path $fa) {
    $t = @(Get-Content $fa | Where-Object { $_ -match 'PASS=|FAIL=' } | Select-Object -Last 1)
    Log ("e2e-api tail: " + ($t -join ' '))
}
Log "chain exit 0"
exit 0