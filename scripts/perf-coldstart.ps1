# perf-coldstart.ps1 — Agent F task-4 cold-start measurement.
# Measures process launch -> first successful GET /api/v1/health (200).
# The app reads its port from <APPDATA>\TokenMonitor\config.json (main.go probes
# settings.Network.Port BEFORE binding; there is NO --port CLI flag), so we
# PRE-SEED a config with network.port=9194 to avoid colliding with the :9191
# baseline instance. One FIRST-LAUNCH trial (fresh dir: DB schema migration runs)
# and three RESTART trials (warm dir: config+DB already present). Writes JSON.
#
# Usage: pwsh -File perf-coldstart.ps1  (writes docs/evidence/perf/perf-coldstart.json)
$ErrorActionPreference = "Continue"
$root = Split-Path -Parent $PSScriptRoot
$ev = Join-Path $root "docs\evidence\perf"
New-Item -ItemType Directory -Force -Path $ev | Out-Null
$exe = Join-Path $root "build\bin\TokenMonitor.exe"
if (-not (Test-Path $exe)) { Write-Host "EXE not found: $exe"; exit 1 }
$curl = "C:\Windows\System32\curl.exe"; if (-not (Test-Path $curl)) { $curl = "curl" }
$PORT = 9194
$healthUrl = "http://127.0.0.1:$PORT/api/v1/health"
$engineUrl = "http://127.0.0.1:9091"

function Seed-Config {
    param([string]$Appdata)
    $dir = Join-Path $Appdata "TokenMonitor"
    New-Item -ItemType Directory -Force -Path $dir | Out-Null
    $cfg = [ordered]@{
        demo_mode   = $false
        engine      = [ordered]@{ type = "basalt"; base_url = $engineUrl }
        collection  = [ordered]@{ engine_interval_ms = 1000; hardware_interval_ms = 2000; slots_interval_ms = 1000; request_retention_days = 30; history_retention_days = 366 }
        network     = [ordered]@{ lan_enabled = $false; port = $PORT; bind_address = "127.0.0.1" }
        appearance  = [ordered]@{ theme = "light" }
    }
    [System.IO.File]::WriteAllText((Join-Path $dir "config.json"), ($cfg | ConvertTo-Json -Depth 6))
}

function Wait-Health {
    param([int]$ProcId, [int]$TimeoutMs = 30000)
    $t0 = Get-Date
    while (((Get-Date) - $t0).TotalMilliseconds -lt $TimeoutMs) {
        $alive = (tasklist /FI "PID eq $ProcId" /FO CSV /NH 2>$null | Select-String "TokenMonitor")
        if (-not $alive) { return @{ ok = $false; ms = -1; reason = "process exited early (port conflict?)" } }
        $code = & $curl -s -o NUL -m 2 -w "%{http_code}" $healthUrl 2>$null
        if ($code -eq "200") {
            $ms = [math]::Round(((Get-Date) - $t0).TotalMilliseconds)
            return @{ ok = $true; ms = $ms; reason = "" }
        }
        Start-Sleep -Milliseconds 50
    }
    return @{ ok = $false; ms = -1; reason = "timeout" }
}

function Stop-App {
    param([int]$ProcId)
    try { Stop-Process -Id $ProcId -Force -ErrorAction SilentlyContinue } catch {}
    $t0 = Get-Date
    while (((Get-Date) - $t0).TotalSeconds -lt 5) {
        $c = Get-NetTCPConnection -LocalPort $PORT -State Listen -ErrorAction SilentlyContinue
        if (-not $c) { break }
        Start-Sleep -Milliseconds 200
    }
}

$results = @()

# --- FIRST-LAUNCH trial (fresh dir: pre-seeded config, NO db -> schema migration) ---
$freshAppdata = Join-Path $env:TEMP "tm-coldstart"
if (Test-Path $freshAppdata) { Remove-Item -Recurse -Force $freshAppdata }
New-Item -ItemType Directory -Force -Path $freshAppdata | Out-Null
Seed-Config $freshAppdata
$env:APPDATA = $freshAppdata
$env:TOKENMONITOR_DEBUG = "1"
$p = Start-Process -FilePath $exe -PassThru -WindowStyle Hidden
$r = Wait-Health $p.Id
$results += [ordered]@{ trial = "first_launch"; appdata = "fresh(config seeded, db new)"; healthy = $r.ok; cold_start_ms = $r.ms; reason = $r.reason }
Write-Host ("first_launch: healthy={0} ms={1} {2}" -f $r.ok, $r.ms, $r.reason)
Stop-App $p.Id
Start-Sleep -Seconds 1

# --- RESTART trials (warm dir: config+db present, no migration) ---
for ($i = 1; $i -le 3; $i++) {
    $p = Start-Process -FilePath $exe -PassThru -WindowStyle Hidden
    $r = Wait-Health $p.Id
    $results += [ordered]@{ trial = "restart_$i"; appdata = "warm(config+db present)"; healthy = $r.ok; cold_start_ms = $r.ms; reason = $r.reason }
    Write-Host ("restart_${i}: healthy={0} ms={1} {2}" -f $r.ok, $r.ms, $r.reason)
    Stop-App $p.Id
    Start-Sleep -Milliseconds 800
}

$healthyMs = @($results | Where-Object { $_.healthy } | ForEach-Object { $_.cold_start_ms })
$summary = [ordered]@{}
if ($healthyMs.Count) {
    $m = $healthyMs | Measure-Object -Minimum -Maximum -Average
    $summary = [ordered]@{ n_ok = $healthyMs.Count; min_ms = $m.Minimum; avg_ms = [math]::Round($m.Average); max_ms = $m.Maximum }
}
$report = [ordered]@{ measured_at = (Get-Date).ToString("yyyy-MM-dd HH:mm:ss"); exe = $exe; port = $PORT; trials = $results; summary = $summary }
[System.IO.File]::WriteAllText((Join-Path $ev "perf-coldstart.json"), ($report | ConvertTo-Json -Depth 8))
Write-Host "PERF-COLDSTART DONE -> docs\evidence\perf\perf-coldstart.json"