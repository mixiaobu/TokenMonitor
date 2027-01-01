# v105-instance.ps1 - v1.0.5 verification (Agent F): isolated TokenMonitor
# instance launcher for baseline / post-integration runs.
#
# Isolation recipe (v1.0.4 plan.md Sec0.3, proven):
#   - TM_INSTANCE=<suffix>   single-instance kernel objects get the suffix
#   - APPDATA=<temp dir>     config lands at <APPDATA>\TokenMonitor\config.json
#                            (DataDir appends \TokenMonitor; one level up = ignored)
#   - network.port           free port, bind 127.0.0.1
#   - config.json written WITHOUT UTF-8 BOM (explicit UTF8Encoding($false))
#   - desktop.start_minimized=true  the test window does not cover the desktop
#   - WebView2 profile: <APPDATA>\<exe-name>.exe\EBWebView - isolated by the
#     redirected APPDATA; copying the exe to a new path gives an even cleaner
#     profile (not needed here).
#
# The user's own instance (port 9191) is NEVER touched.
#
# Usage (repo root, PS 5.1):
#   start baseline (v1.0.4 release exe, port 9197):
#     powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v105-instance.ps1 `
#       -Action Start -Port 9197 -Instance v105f-base -Exe release\TokenMonitor.exe
#   status / stop:
#     powershell.exe ... -File scripts\v105-instance.ps1 -Action Status -Instance v105f-base
#     powershell.exe ... -File scripts\v105-instance.ps1 -Action Stop   -Instance v105f-base
#
# Options:
#   -Action Start|Stop|Status   (default Start)
#   -Port N                     listen port (default 9197)
#   -Instance NAME              TM_INSTANCE suffix + appdata subdir name
#   -Exe PATH                   executable (default release\TokenMonitor.exe)
#   -EngineUrl URL              engine base url (default http://127.0.0.1:9091)
#   -AppData DIR                isolated APPDATA root (default tmp\v105-<instance>-appdata)
#   -Force                      overwrite an existing config.json
#
# Exit code: 0 = ok; 1 = failure; 2 = bad usage. ASCII only.

param(
    [ValidateSet("Start", "Stop", "Status")]
    [string]$Action = "Start",
    [int]$Port = 9197,
    [string]$Instance = "v105f",
    [string]$Exe = "",
    [string]$EngineUrl = "http://127.0.0.1:9091",
    [string]$AppData = "",
    [switch]$Force
)

$ErrorActionPreference = "Stop"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }

if ($Exe -eq "") { $Exe = Join-Path $repo "release\TokenMonitor.exe" }
if (-not [System.IO.Path]::IsPathRooted($Exe)) { $Exe = Join-Path $repo $Exe }
if ($AppData -eq "") { $AppData = Join-Path $repo ("tmp\v105-" + $Instance + "-appdata") }
if (-not [System.IO.Path]::IsPathRooted($AppData)) { $AppData = Join-Path $repo $AppData }

$cfgDir = Join-Path $AppData "TokenMonitor"
$cfgPath = Join-Path $cfgDir "config.json"
$pidFile = Join-Path $AppData "instance.pid"
$logFile = Join-Path $AppData "instance.log"

function Get-InstancePid {
    if (Test-Path $pidFile) {
        $raw = (Get-Content $pidFile -Raw).Trim()
        $n = 0
        if ([int]::TryParse($raw, [ref]$n) -and $n -gt 0) {
            $proc = Get-Process -Id $n -ErrorAction SilentlyContinue
            if ($proc) { return $n }
        }
    }
    return 0
}

function Write-Config {
    if ((Test-Path $cfgPath) -and (-not $Force)) {
        Write-Host "config exists: $cfgPath (use -Force to overwrite)"
        return
    }
    if (-not (Test-Path $cfgDir)) { New-Item -ItemType Directory -Force -Path $cfgDir | Out-Null }
    $cfg = [ordered]@{
        demo_mode   = $false
        engine      = [ordered]@{ type = "basalt"; base_url = $EngineUrl }
        collection  = [ordered]@{
            engine_interval_ms     = 1000
            hardware_interval_ms   = 2000
            slots_interval_ms      = 1000
            request_retention_days = 30
            history_retention_days = 366
        }
        network     = [ordered]@{ lan_enabled = $false; port = $Port; bind_address = "127.0.0.1" }
        appearance  = [ordered]@{ theme = "light" }
        desktop     = [ordered]@{ close_to_tray = $true; start_minimized = $true }
    }
    $json = $cfg | ConvertTo-Json -Depth 6
    # UTF-8 WITHOUT BOM (PS 5.1 Set-Content default adds BOM; the Go config
    # reader rejects it on the first key).
    [System.IO.File]::WriteAllText($cfgPath, $json, (New-Object System.Text.UTF8Encoding($false)))
    Write-Host "config written: $cfgPath (port $Port, engine $EngineUrl)"
}

function Wait-Health {
    param([int]$TimeoutSec = 40)
    $url = "http://127.0.0.1:$Port/api/v1/health"
    $deadline = (Get-Date).AddSeconds($TimeoutSec)
    while ((Get-Date) -lt $deadline) {
        try {
            $r = Invoke-RestMethod -Uri $url -TimeoutSec 3
            if ($r.status -eq "ok") {
                Write-Host ("health ok: version=" + $r.version + " server_today=" + $r.server_today)
                return $true
            }
        } catch { }
        Start-Sleep -Milliseconds 500
    }
    return $false
}

switch ($Action) {
    "Start" {
        $running = Get-InstancePid
        if ($running -ne 0) {
            Write-Host "instance already running (pid $running, $pidFile); stop it first or use another -Instance"
            exit 1
        }
        if (-not (Test-Path $Exe)) {
            Write-Host "ERROR: exe not found: $Exe"
            exit 2
        }
        # port sanity: refuse to collide with a live listener
        $probe = Test-NetConnection -ComputerName 127.0.0.1 -Port $Port -InformationLevel Quiet -WarningAction SilentlyContinue
        if ($probe) {
            Write-Host "ERROR: port $Port already has a listener (wrong -Port? user instance?)"
            exit 1
        }
        Write-Config
        $env:TM_INSTANCE = $Instance
        $env:APPDATA = $AppData
        Write-Host ("launching: " + $Exe)
        Write-Host ("  TM_INSTANCE=" + $Instance + "  APPDATA=" + $AppData)
        # Exit forensics (main.go writeExitRecord): isolated instances on this
        # shared machine sometimes die silently (WebView2 browser-process crash
        # -> os.Exit(-1), main.go header); the exit file records code+reason.
        $env:TM_EXIT_FILE = Join-Path $AppData "exit.txt"
        $proc = Start-Process -FilePath $Exe -WorkingDirectory (Split-Path -Parent $Exe) `
            -PassThru -WindowStyle Normal `
            -RedirectStandardOutput $logFile -RedirectStandardError ($logFile + ".err")
        [System.IO.File]::WriteAllText($pidFile, [string]$proc.Id, (New-Object System.Text.UTF8Encoding($false)))
        Write-Host ("pid=" + $proc.Id + "  pidfile=" + $pidFile + "  log=" + $logFile)
        if (-not (Wait-Health)) {
            Write-Host "ERROR: health not ok within 40s; see $logFile"
            exit 1
        }
        Write-Host ("READY: http://127.0.0.1:$Port")
        exit 0
    }
    "Stop" {
        $pid0 = Get-InstancePid
        if ($pid0 -eq 0) {
            Write-Host "no running instance recorded ($pidFile missing or stale)"
            exit 0
        }
        Write-Host "stopping pid $pid0 ..."
        Stop-Process -Id $pid0 -Force -ErrorAction SilentlyContinue
        Start-Sleep -Milliseconds 800
        Remove-Item $pidFile -ErrorAction SilentlyContinue
        Write-Host "stopped."
        exit 0
    }
    "Status" {
        $pid0 = Get-InstancePid
        if ($pid0 -eq 0) {
            Write-Host "status: NOT RUNNING ($pidFile missing or stale)"
            exit 0
        }
        Write-Host "status: running pid $pid0"
        try {
            $r = Invoke-RestMethod -Uri "http://127.0.0.1:$Port/api/v1/health" -TimeoutSec 3
            Write-Host ("health: " + ($r | ConvertTo-Json -Compress -Depth 2))
        } catch {
            Write-Host ("health: UNREACHABLE on port $Port - " + $_.Exception.Message)
        }
        exit 0
    }
}