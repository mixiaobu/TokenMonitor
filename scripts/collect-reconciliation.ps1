# collect-reconciliation.ps1 — Agent F evidence collection (PHASE4-HW-RECONCILIATION).
# Gathers: nvidia-smi CSV samples, PowerShell system/memory counters, and the
# running app's REST snapshots. Writes everything to docs/evidence/ with UTC+8
# timestamps. Run from the TokenMonitor directory.
$ErrorActionPreference = "Continue"
$root = Split-Path -Parent $PSScriptRoot
$ev = Join-Path $root "docs\evidence"
New-Item -ItemType Directory -Force -Path $ev | Out-Null

function Stamp { (Get-Date).ToString("yyyy-MM-dd HH:mm:ss") }

# --- 1. nvidia-smi: 3 samples ~2s apart (instantaneous values drift) -------
$fields = "index,name,uuid,pci.bus_id,driver_version,driver_model.current,utilization.gpu,utilization.memory,memory.total,memory.used,memory.free,temperature.gpu,clocks.sm,clocks.mem,fan.speed,power.draw,pstate"
for ($i = 1; $i -le 3; $i++) {
    $ts = Stamp
    $out = Join-Path $ev "nvidia-smi-$i.csv"
    nvidia-smi --query-gpu=$fields --format=csv | Set-Content -Encoding utf8 $out
    Write-Host "[$ts] nvidia-smi sample $i -> $out"
    if ($i -lt 3) { Start-Sleep -Seconds 2 }
}

# --- 2. PowerShell system counters ------------------------------------------
$sysInfo = [ordered]@{}
$sysInfo.collected_at = Stamp

# 2a. GlobalMemoryStatusEx (the exact API the app's SysProvider uses)
$gmSrc = @"
using System;
using System.Runtime.InteropServices;
public class GM {
    [StructLayout(LayoutKind.Sequential)]
    public class MSL {
        public uint dwLength; public uint dwMemoryLoad;
        public ulong ullTotalPhys; public ulong ullAvailPhys;
        public ulong ullTotalPageFile; public ulong ullAvailPageFile;
        public ulong ullTotalVirtual; public ulong ullAvailVirtual;
        public ulong ullAvailExtendedVirtual;
    }
    [DllImport("kernel32.dll")] public static extern bool GlobalMemoryStatusEx([In, Out] MSL buf);
}
"@
try {
    Add-Type -TypeDefinition $gmSrc -ErrorAction Stop
    $buf = [GM+MSL]::new()
    $buf.dwLength = [System.Runtime.InteropServices.Marshal]::SizeOf($buf)
    [void][GM]::GlobalMemoryStatusEx($buf)
    $sysInfo.gmsx = [ordered]@{
        memory_load_pct   = $buf.dwMemoryLoad
        total_phys_bytes  = $buf.ullTotalPhys
        avail_phys_bytes  = $buf.ullAvailPhys
        total_page_bytes  = $buf.ullTotalPageFile
        avail_page_bytes  = $buf.ullAvailPageFile
        total_virtual     = $buf.ullTotalVirtual
        avail_virtual     = $buf.ullAvailVirtual
    }
} catch { $sysInfo.gmsx = "Add-Type failed: $_" }

# 2b. CIM: computer system / processors / OS / pagefile
try {
    $cs = Get-CimInstance Win32_ComputerSystem
    $sysInfo.computer_system = [ordered]@{
        num_processors_sockets = $cs.NumberOfProcessors
        total_physical_bytes   = $cs.TotalPhysicalMemory
        manufacturer           = $cs.Manufacturer
        model                  = $cs.Model
    }
} catch { $sysInfo.computer_system = "ERR: $_" }
try {
    $procs = @(Get-CimInstance Win32_Processor)
    $sysInfo.processors = @($procs | ForEach-Object {
        [ordered]@{
            device_id            = $_.DeviceID
            name                 = $_.Name
            number_of_cores      = $_.NumberOfCores
            number_of_logical    = $_.NumberOfLogicalProcessors
            max_clock_mhz        = $_.MaxClockSpeed
        }
    })
    $sysInfo.processor_totals = [ordered]@{
        sockets   = $procs.Count
        cores     = ($procs | Measure-Object NumberOfCores -Sum).Sum
        threads   = ($procs | Measure-Object NumberOfLogicalProcessors -Sum).Sum
    }
} catch { $sysInfo.processors = "ERR: $_" }
try {
    $os = Get-CimInstance Win32_OperatingSystem
    $sysInfo.os = [ordered]@{
        caption             = $os.Caption
        version             = $os.Version
        free_phys_MB        = $os.FreePhysicalMemory   # KB
        total_visible_MB    = $os.TotalVisibleMemorySize # KB
    }
} catch { $sysInfo.os = "ERR: $_" }
try {
    $pf = @(Get-CimInstance Win32_PageFileUsage)
    $sysInfo.pagefiles = @($pf | ForEach-Object { [ordered]@{ name=$_.Name; alloc_MB=$_.AllocatedBaseSize; peak_MB=$_.PeakUsage; current_MB=$_.CurrentUsage } })
} catch { $sysInfo.pagefiles = "ERR: $_" }

# 2c. CPU utilization via Get-Counter (2-sample delta, ~2s)
try {
    $c1 = (Get-Counter '\Processor(_Total)\% Processor Time' -ErrorAction Stop).CounterSamples[0].CookedValue
    Start-Sleep -Seconds 2
    $c2 = (Get-Counter '\Processor(_Total)\% Processor Time' -ErrorAction Stop).CounterSamples[0].CookedValue
    # First counter sample is already a rate over the install-to-now window;
    # the second is the true 2s delta. Report both.
    $sysInfo.cpu_percent_get_counter = [ordered]@{ first_sample = $c1; second_sample_2s = $c2 }
} catch { $sysInfo.cpu_percent_get_counter = "ERR: $_" }

# 2d. GPU utilization cross-check via Get-Counter (if the driver exposes it)
try {
    $gc = Get-Counter '\GPU Process Memory(_Total)\ Dedicated Usage' -MaxSamples 1 -ErrorAction Stop
    $sysInfo.gpu_counter_probe = "ok"
} catch { $sysInfo.gpu_counter_probe = "not exposed: $($_.Exception.Message)" }

$sysInfo | ConvertTo-Json -Depth 6 | Set-Content -Encoding utf8 (Join-Path $ev "powershell-system.json")
Write-Host "[$(Stamp)] powershell-system.json written"

# --- 3. App REST snapshots ---------------------------------------------------
$app = @{}
$app.collected_at = Stamp
try {
    $raw = Invoke-WebRequest -Uri "http://127.0.0.1:9191/api/v1/system" -UseBasicParsing -TimeoutSec 10
    $app.system_status_http = $raw.StatusCode
    $app.system_status = $raw.Content | ConvertFrom-Json
    $raw.Content | Set-Content -Encoding utf8 (Join-Path $ev "app-system-status.json")
} catch { $app.system_status = "ERR: $_" }
foreach ($m in @("gpu_util","gpu_mem","gpu_temp","cpu","mem")) {
    try {
        $u = "http://127.0.0.1:9191/api/v1/system/history?metric=$m&window=15m&gpu=0"
        $r = Invoke-WebRequest -Uri $u -UseBasicParsing -TimeoutSec 10
        $j = $r.Content | ConvertFrom-Json
        $pts = @($j.points)
        $app["history_$m"] = [ordered]@{
            http        = $r.StatusCode
            count       = $pts.Count
            first_ts    = if ($pts.Count) { $pts[0].ts } else { $null }
            last_ts     = if ($pts.Count) { $pts[-1].ts } else { $null }
            last_value  = if ($pts.Count) { $pts[-1].value } else { $null }
            null_count  = @($pts | Where-Object { $null -eq $_.value }).Count
        }
    } catch { $app["history_$m"] = "ERR: $_" }
}
$app | ConvertTo-Json -Depth 8 | Set-Content -Encoding utf8 (Join-Path $ev "app-rest.json")
Write-Host "[$(Stamp)] app-rest.json written"
Write-Host "COLLECTION DONE"