# stability-phase-driver.ps1 — Agent F, Phase 5: detached phase-label driver for stability runs.
# Writes -PhaseFile at scheduled wall-clock times so stability-monitor.ps1 picks the phase up
# on its next tick. Reusable for the final candidate run.
# Usage: Start-Process pwsh -ArgumentList '-File','scripts\stability-phase-driver.ps1',
#          '-PhaseFile','docs\evidence\stability-phase2.txt',
#          '-Schedule','09:40=P2-multi-client,09:55=P3-minimized,10:05=P4-page-switching,10:20=P5-idle-recovery'
param(
    [string]$PhaseFile = "docs\evidence\stability-phase.txt",
    [string]$Schedule  = "",   # "HH:mm=label,HH:mm=label,..."
    [string]$EndAfter  = ""    # optional "HH:mm" — exit after this time (default: after last entry + 1 min)
)
$ErrorActionPreference = "Continue"
$root = Split-Path -Parent $PSScriptRoot
if (-not [System.IO.Path]::IsPathRooted($PhaseFile)) { $PhaseFile = Join-Path $root $PhaseFile }
$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
$entries = @()
foreach ($pair in $Schedule.Split(',')) {
    if ($pair -notmatch '^(\d{1,2}:\d{2})=(.+)$') { continue }
    $t = [datetime]::ParseExact($Matches[1], "HH:mm", $null)
    $now = Get-Date
    $t = Get-Date -Year $now.Year -Month $now.Month -Day $now.Day -Hour $t.Hour -Minute $t.Minute -Second 0
    if ($t -lt $now) { $t = $t.AddDays(1) }   # tonight's schedule; cross-midnight handled by caller
    $entries += [pscustomobject]@{ At = $t; Label = $Matches[2].Trim() }
}
$entries = $entries | Sort-Object At
if ($entries.Count -eq 0) { Write-Host "no schedule entries"; exit 1 }
$endTime = if ($EndAfter) {
    $t = [datetime]::ParseExact($EndAfter, "HH:mm", $null); $now = Get-Date
    $t = Get-Date -Year $now.Year -Month $now.Month -Day $now.Day -Hour $t.Hour -Minute $t.Minute -Second 0
    if ($t -lt $now) { $t = $t.AddDays(1) }; $t
} else { $entries[-1].At.AddMinutes(1) }
Write-Host ("phase-driver: {0} entries, end {1:HH:mm}" -f $entries.Count, $endTime)
while ((Get-Date) -lt $endTime) {
    foreach ($e in $entries) {
        if ((Get-Date) -ge $e.At -and -not $e.Done) {
            $e.Done = $true
            [System.IO.File]::WriteAllText($PhaseFile, $e.Label, $utf8NoBom)
            $line = "{0} phase={1}" -f (Get-Date).ToString("yyyy-MM-dd HH:mm:ss"), $e.Label
            Write-Host $line
            [System.IO.File]::AppendAllText($PhaseFile + ".driver.log", $line + "`r`n", $utf8NoBom)
        }
    }
    Start-Sleep -Seconds 5
}
Write-Host "phase-driver: done"