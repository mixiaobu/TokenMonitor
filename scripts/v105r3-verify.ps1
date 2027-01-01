# v105r3-verify.ps1 - v1.0.5 R3 real-Basalt READ-ONLY verification (Agent B).
#
# Contract R3 section 7: verify against the REAL Basalt engine (9091) WITHOUT
# restarting it, WITHOUT changing the user's config/database and WITHOUT
# large-scale tasks. The instance runs on an ISOLATED COPY of the user's
# appdata (config + monitor.db copied; the originals are hash-verified
# untouched at the end), on its own port, with its own TM_INSTANCE suffix.
#
# Phases:
#   P0 setup        copy user appdata, hash originals, patch the COPY's
#                   network block (port/bind/lan) + fast poll intervals.
#   P1 launch       isolated instance -> health.
#   P2 smoke        health/overview/summary/trend/system/settings (loopback),
#                   incl. NVML-backed GPU block.
#   P3 gate matrix  contract R3 section 6: /api/v1/debug/* + usage/status are
#                   loopback-only (403 forbidden_remote from the LAN IP);
#                   the LAN UI endpoints stay 200.
#   P4 SSE frames   one client receives hello + snapshot on connect.
#   P5 before       daily_usage totals (paginated) + ring baselines.
#   P6 throughput   ONE small single-concurrency engine request drives the
#                   live KPI (decode_tok_s > 0) and grows the throughput
#                   ring points (bounded); the request lands in today's
#                   stats + the engine request ring (<= 12 entries).
#   P7 after        daily_usage re-read: historical days IDENTICAL, today
#                   may only grow by the observed requests; original user
#                   files (config/monitor.db+wal+shm) hash-identical.
#   P8 sse counters /api/v1/debug/sse reflects the P4 client.
#   P9 teardown     WM_QUERYENDSESSION -> tray: exit 0 + port released.
#
# Usage (repo root, PS 5.1):
#   powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\v105r3-verify.ps1
#   (optional: -LanIP 192.168.x.x to pin the LAN address used in P3)
# ASCII only. Exit 0 = all checks passed.
param(
    [int]$Port = 9211,
    [string]$Instance = "v105r3v",
    [string]$Engine = "http://127.0.0.1:9091",
    [string]$Exe = "",
    [string]$OutDir = "",
    [string]$LanIP = ""
)
$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent $PSScriptRoot
if (-not $repo) { $repo = (Get-Location).Path }
if ($Exe -eq "") { $Exe = Join-Path $repo "tmp\v105r3\TokenMonitor.exe" }
if (-not [System.IO.Path]::IsPathRooted($Exe)) { $Exe = Join-Path $repo $Exe }
if ($OutDir -eq "") { $OutDir = Join-Path $repo "shots\v105r3-verify" }
if (-not [System.IO.Path]::IsPathRooted($OutDir)) { $OutDir = Join-Path $repo $OutDir }
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Force -Path $OutDir | Out-Null }
if (-not (Test-Path $Exe)) { Write-Host "ERROR: exe not found: $Exe (build: go build -tags production -o tmp\v105r3\TokenMonitor.exe .)"; exit 2 }

$script:Results = @()
function Add-Result([string]$phase, [string]$check, [bool]$pass, [string]$detail) {
    $script:Results += [pscustomobject]@{ phase = $phase; check = $check; pass = $pass; detail = $detail }
    Write-Host ("[{0}] {1,-46} {2}  {3}" -f $phase, $check, $(if ($pass) { "PASS" } else { "FAIL" }), $detail)
}
function Log([string]$m) { Write-Host ("[{0:HH:mm:ss}] {1}" -f (Get-Date), $m) }

Add-Type -AssemblyName System.Net.Http

# ---------------------------------------------------------------------------
# P0: engine precondition + user-data snapshot (hashes) + isolated copy.
# ---------------------------------------------------------------------------
$userData = Join-Path $env:APPDATA "TokenMonitor"
$origMonitor = Join-Path $userData "monitor.db"
if (-not (Test-Path $origMonitor)) { Log "ERROR: user monitor.db not found at $userData"; exit 2 }

# Hash the originals FIRST (before anything can touch them).
$script:OrigHashes = @{}
foreach ($f in @("config.json", "monitor.db", "monitor.db-wal", "monitor.db-shm")) {
    $p = Join-Path $userData $f
    if (Test-Path $p) { $script:OrigHashes[$f] = (Get-FileHash $p -Algorithm SHA256).Hash }
}

try {
    $eh = Invoke-RestMethod "$Engine/health" -TimeoutSec 5
    Add-Result "P0" "engine 9091 reachable" ($eh.status -eq "ok") ("service=" + $eh.service + " model=" + $eh.model)
} catch {
    Add-Result "P0" "engine 9091 reachable" $false $_.Exception.Message
    Log "FATAL: engine unreachable - real-Basalt verification impossible"; exit 2
}

# Refuse to collide with a live listener on the port.
if (Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue) {
    Log "ERROR: port $Port already has a listener"; exit 2
}

# Isolated copy: config.json + monitor.db(+wal/shm). mock.db is demo-only
# (demo_mode=false here) and window-state is geometry-only: both skipped.
$copyDir = Join-Path $repo ("tmp\" + $Instance + "-appdata\TokenMonitor")
if (Test-Path (Join-Path $repo ("tmp\" + $Instance + "-appdata"))) {
    Remove-Item (Join-Path $repo ("tmp\" + $Instance + "-appdata")) -Recurse -Force
}
New-Item -ItemType Directory -Force -Path $copyDir | Out-Null
Copy-Item (Join-Path $userData "config.json") $copyDir
foreach ($f in @("monitor.db", "monitor.db-wal", "monitor.db-shm")) {
    if (Test-Path (Join-Path $userData $f)) { Copy-Item (Join-Path $userData $f) $copyDir }
}
# Patch ONLY the copy: isolation (own port, LAN bind) + faster polling so the
# short verification window observes records promptly. Engine base_url stays
# at the user's value unless -Engine overrides it.
$cfgObj = Get-Content (Join-Path $copyDir "config.json") -Raw | ConvertFrom-Json
$cfgObj.network.port = $Port
$cfgObj.network.bind_address = "0.0.0.0"
$cfgObj.network.lan_enabled = $true
$cfgObj.collection.engine_interval_ms = 1000
$cfgObj.collection.slots_interval_ms = 1000
if ($Engine -ne "http://127.0.0.1:9091") { $cfgObj.engine.base_url = $Engine }
[System.IO.File]::WriteAllText((Join-Path $copyDir "config.json"), ($cfgObj | ConvertTo-Json -Depth 10), (New-Object System.Text.UTF8Encoding($false)))
Add-Result "P0" "isolated appdata copy created" $true ("copy=" + $copyDir + " (originals untouched)")

# LAN IP auto-detection (physical adapters only; override with -LanIP).
if ($LanIP -eq "") {
    $adapters = Get-NetAdapter -ErrorAction SilentlyContinue | Where-Object {
        $_.Status -eq "Up" -and ($_.PhysicalMediaType -eq "802.3" -or $_.PhysicalMediaType -eq "Native80211")
    }
    foreach ($a in $adapters) {
        $ip = Get-NetIPAddress -InterfaceAlias $a.Name -AddressFamily IPv4 -ErrorAction SilentlyContinue |
            Where-Object { $_.IPAddress -notlike "169.254.*" -and $_.IPAddress -notlike "127.*" } |
            Select-Object -First 1
        if ($ip) { $LanIP = $ip.IPAddress; break }
    }
}
if ($LanIP -eq "") { Log "ERROR: could not auto-detect a LAN IPv4; pass -LanIP"; exit 2 }
Log "LAN IP for gate checks: $LanIP"
$Base = "http://127.0.0.1:$Port"
$LanBase = "http://${LanIP}:$Port"

# ---------------------------------------------------------------------------
# P1: launch the isolated instance.
# ---------------------------------------------------------------------------
$appdataRoot = Join-Path $repo ("tmp\" + $Instance + "-appdata")
$env:TM_INSTANCE = $Instance
$env:APPDATA = $appdataRoot
$exitFile = Join-Path $appdataRoot "exit-info.txt"
$env:TM_EXIT_FILE = $exitFile
if (Test-Path $exitFile) { Remove-Item $exitFile -Force }
$logOut = Join-Path $appdataRoot "verify.out"
$logErr = Join-Path $appdataRoot "verify.err"
$proc = Start-Process cmd.exe -ArgumentList ("/c " + $Exe + " > " + $logOut + " 2> " + $logErr) `
    -WorkingDirectory (Split-Path -Parent $Exe) -PassThru -WindowStyle Hidden
$healthy = $false
for ($w = 0; $w -lt 60; $w++) {
    Start-Sleep -Milliseconds 500
    try { $h = Invoke-RestMethod "$Base/api/v1/health" -TimeoutSec 2; if ($h.status) { $healthy = $true; break } } catch { }
}
Add-Result "P1" "instance healthy on isolated port" $healthy ("port=$Port wrapper pid=" + $proc.Id)
if (-not $healthy) { Log "FATAL: instance never became healthy"; try { $proc.Kill() } catch { }; exit 1 }
$appPid = 0
$c = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
if ($c) { $appPid = [int]$c.OwningProcess }

# ---------------------------------------------------------------------------
# P2: smoke (loopback) - the six read surfaces of the release.
# ---------------------------------------------------------------------------
function Get-Json([string]$url) {
    return Invoke-RestMethod $url -TimeoutSec 15
}
try {
    $r = Get-Json "$Base/api/v1/health"
    Add-Result "P2" "health" ($r.status -eq "ok" -and $r.version) ("version=" + $r.version)
} catch { Add-Result "P2" "health" $false $_.Exception.Message }
try {
    $r = Get-Json "$Base/api/v1/overview"
    $ok = ($null -ne $r.engine) -and ($null -ne $r.today) -and ($null -ne $r.live)
    Add-Result "P2" "overview" $ok ("engine_online=" + $r.engine.online + " today_req=" + $r.today.request_count)
} catch { Add-Result "P2" "overview" $false $_.Exception.Message }
try {
    $r = Get-Json "$Base/api/v1/usage/summary?range=7d"
    Add-Result "P2" "usage/summary?range=7d" ($null -ne $r.summary) ("completeness=" + $r.summary.completeness)
} catch { Add-Result "P2" "usage/summary?range=7d" $false $_.Exception.Message }
try {
    $r = Get-Json "$Base/api/v1/usage/trend?range=7d"
    Add-Result "P2" "usage/trend?range=7d" ($null -ne $r.granularity -and $null -ne $r.points) ("granularity=" + $r.granularity + " points=" + @($r.points).Count)
} catch { Add-Result "P2" "usage/trend?range=7d" $false $_.Exception.Message }
try {
    # The system response nests the status under "system"; NVML samples land
    # on the hardware cadence (2s), so allow a short retry window.
    $sysCheck = $false; $sysDetail = ""
    for ($w = 0; $w -lt 12; $w++) {
        try {
            $r = Get-Json "$Base/api/v1/system"
            $sys = $r.system
            $gpus = @()
            if ($null -ne $sys.gpus) { $gpus = @($sys.gpus) }
            $nvml = $false; $samples = [int64]-1
            if ($null -ne $sys.status) { $nvml = [bool]$sys.status.nvml_available; $samples = [int64]$sys.status.samples }
            $sysCheck = ($gpus.Count -ge 1 -and $nvml -and $samples -ge 1)
            $sysDetail = "gpus=" + $gpus.Count + " nvml=" + $nvml + " samples=" + $samples + " (waited " + ($w * 1) + "s)"
            if ($sysCheck) { break }
        } catch { $sysDetail = $_.Exception.Message }
        Start-Sleep -Seconds 1
    }
    Add-Result "P2" "system (NVML gpus)" $sysCheck $sysDetail
} catch { Add-Result "P2" "system (NVML gpus)" $false $_.Exception.Message }
try {
    $r = Get-Json "$Base/api/v1/settings"
    $s = $r.settings
    $ok = ($null -ne $s.about.version) -and ($null -ne $s.about.data_dir) -and ($null -ne $s.engine.api_key_masked)
    Add-Result "P2" "settings (about+key mask)" $ok ("version=" + $s.about.version + " api_key_set=" + $s.engine.api_key_set + " masked=[" + $s.engine.api_key_masked + "]")
} catch { Add-Result "P2" "settings (about+key mask)" $false $_.Exception.Message }

# ---------------------------------------------------------------------------
# P3: gate matrix (contract R3 section 6). Loopback 200 / LAN 403 forbidden_remote.
# ---------------------------------------------------------------------------
function Get-Status([string]$url, [string]$method = "GET") {
    # HttpClient reads 2xx AND 4xx bodies reliably. PS 5.1's
    # Invoke-WebRequest exception path can hand back an EMPTY response
    # stream (observed on the 403 gate checks below).
    $hc = New-Object System.Net.Http.HttpClient
    $hc.Timeout = [TimeSpan]::FromSeconds(10)
    try {
        if ($method -eq "POST") {
            $sc = New-Object System.Net.Http.StringContent("", [System.Text.Encoding]::UTF8, "application/json")
            $resp = $hc.PostAsync($url, $sc).Result
        } else {
            $resp = $hc.GetAsync($url).Result
        }
        $body = $resp.Content.ReadAsStringAsync().Result
        return @{ code = [int]$resp.StatusCode; body = $body }
    } catch {
        return @{ code = -1; body = $_.Exception.Message }
    } finally { $hc.Dispose() }
}
function Test-Forbidden($st) {
    if ($st.code -ne 403) { return $false }
    return $st.body -match '"code"\s*:\s*"forbidden_remote"'
}
$gateTargets = @(
    "/api/v1/debug/runtime",
    "/api/v1/debug/window",
    "/api/v1/debug/sse",
    "/api/v1/debug/slowlog",
    "/api/v1/usage/status"
)
foreach ($t in $gateTargets) {
    $st = Get-Status "$Base$t"
    Add-Result "P3" "loopback 200 $t" ($st.code -eq 200) ("code=" + $st.code)
}
# POST needs a valid body (empty body = 400 bad JSON); Get-Status posts "{}"
# which the handler rejects as a bad action -> send the action via a dedicated
# request instead.
$hcW = New-Object System.Net.Http.HttpClient
$hcW.Timeout = [TimeSpan]::FromSeconds(10)
# Separate StringContent per request: the response's disposal owns the
# content passed to it, so one instance cannot serve two POSTs safely.
$respW = $hcW.PostAsync("$Base/api/v1/debug/window", (New-Object System.Net.Http.StringContent('{"action":"show"}', [System.Text.Encoding]::UTF8, "application/json"))).Result
$bodyW = $respW.Content.ReadAsStringAsync().Result
Add-Result "P3" "loopback 200 POST /api/v1/debug/window" ([int]$respW.StatusCode -eq 200 -and $bodyW -match '"ok"\s*:\s*true') ("code=" + [int]$respW.StatusCode + " body=" + $bodyW)
$respWL = $hcW.PostAsync("$LanBase/api/v1/debug/window", (New-Object System.Net.Http.StringContent('{"action":"show"}', [System.Text.Encoding]::UTF8, "application/json"))).Result
$bodyWL = $respWL.Content.ReadAsStringAsync().Result
Add-Result "P3" "LAN 403 POST /api/v1/debug/window" ([int]$respWL.StatusCode -eq 403 -and $bodyWL -match 'forbidden_remote') ("code=" + [int]$respWL.StatusCode + " body=" + $bodyWL)
$hcW.Dispose()
foreach ($t in $gateTargets) {
    $st = Get-Status "$LanBase$t"
    Add-Result "P3" "LAN 403 $t" (Test-Forbidden $st) ("code=" + $st.code)
}
# stats: TOKENMONITOR_DEBUG not set on this instance -> path absent (404) for
# BOTH loopback and LAN (registration gate, contract R3 section 6 comment).
$stStatsLb = Get-Status "$Base/api/v1/debug/stats"
$stStatsLn = Get-Status "$LanBase/api/v1/debug/stats"
Add-Result "P3" "debug/stats 404 both (env gate)" ($stStatsLb.code -eq 404 -and $stStatsLn.code -eq 404) ("lb=" + $stStatsLb.code + " lan=" + $stStatsLn.code)
# LAN UI endpoints stay open.
foreach ($t in @("/api/v1/health", "/api/v1/overview", "/api/v1/usage/summary?range=7d", "/api/v1/settings", "/api/v1/system")) {
    $st = Get-Status "$LanBase$t"
    Add-Result "P3" "LAN 200 $t" ($st.code -eq 200) ("code=" + $st.code)
}

# ---------------------------------------------------------------------------
# P4: SSE single-client frames (hello + snapshot on connect).
# ---------------------------------------------------------------------------
try {
    $hc = New-Object System.Net.Http.HttpClient
    $hc.Timeout = [TimeSpan]::FromSeconds(15)
    $getTask = $hc.GetAsync("$Base/api/v1/events", [System.Net.Http.HttpCompletionOption]::ResponseHeadersRead)
    if (-not $getTask.Wait(5000)) { throw "SSE connect timeout" }
    $sseResp = $getTask.Result
    # .NET Framework's System.Net.Http exposes ReadAsStreamAsync (no
    # synchronous ReadAsStream in this assembly).
    $stream = $sseResp.Content.ReadAsStreamAsync().Result
    $buf = New-Object byte[] 8192
    $sb = New-Object System.Text.StringBuilder
    $deadline = (Get-Date).AddSeconds(8)
    while ((Get-Date) -lt $deadline) {
        $readTask = $stream.ReadAsync($buf, 0, $buf.Length)
        if (-not $readTask.Wait(2000)) { break }
        $n = $readTask.Result
        if ($n -le 0) { break }
        [void]$sb.Append([System.Text.Encoding]::UTF8.GetString($buf, 0, $n))
        $txt = $sb.ToString()
        if (($txt -match "event: hello") -and ($txt -match "event: snapshot")) { break }
    }
    $stream.Close(); $hc.Dispose()
    $txt = $sb.ToString()
    $hasHello = $txt -match "event: hello"
    $hasSnap = $txt -match "event: snapshot"
    Add-Result "P4" "SSE hello+snapshot on connect" ($hasHello -and $hasSnap) ("hello=$hasHello snapshot=$hasSnap bytes=" + $txt.Length)
} catch { Add-Result "P4" "SSE hello+snapshot on connect" $false $_.Exception.Message }

# ---------------------------------------------------------------------------
# P5: BEFORE snapshot - daily totals (paginated) + ring baselines.
# ---------------------------------------------------------------------------
function Get-DailyDays([string]$base) {
    $days = @{}
    $from = (Get-Date).AddDays(-400).ToString("yyyy-MM-dd")
    $to = (Get-Date).ToString("yyyy-MM-dd")
    $page = 1
    while ($page -le 10) {
        $r = Invoke-RestMethod "$base/api/v1/usage/daily?from=$from&to=$to&page=$page&page_size=100&sort=date&order=asc" -TimeoutSec 20
        $items = @($r.page.items)
        foreach ($item in $items) {
            $days[[string]$item.date] = @{ req = [int64]$item.requests; tok = [int64]$item.total_tokens }
        }
        $total = [int]$r.page.total
        if ($items.Count -lt 100 -or $page * 100 -ge $total) { break }
        $page++
    }
    return $days
}
$todayStr = (Get-Date).ToString("yyyy-MM-dd")
$before = Get-DailyDays $Base
$beforeReq = 0; $beforeTok = 0
foreach ($k in $before.Keys) { $beforeReq += $before[$k].req; $beforeTok += $before[$k].tok }
Add-Result "P5" "before snapshot" $true ("days=" + $before.Count + " req_sum=$beforeReq tok_sum=$beforeTok (today=$todayStr)")
$ovBefore = Get-Json "$Base/api/v1/overview"
$todayReqBefore = [int64]$ovBefore.today.request_count
$ringBefore = Get-Json "$Base/api/v1/engine/requests"
$ringBeforeCount = @($ringBefore.items).Count
$tpBefore = Get-Json "$Base/api/v1/engine/throughput?window=1h"
$tpBeforeCount = @($tpBefore.points).Count

# ---------------------------------------------------------------------------
# P6: ONE small single-concurrency engine request -> KPI + ring points.
# ---------------------------------------------------------------------------
try {
    $models = Invoke-RestMethod "$Engine/v1/models" -TimeoutSec 5
    $modelId = [string]$models.data[0].id
    if ($modelId -eq "") { throw "engine reported no model id" }
} catch { $modelId = ""; Add-Result "P6" "engine model id" $false $_.Exception.Message }

if ($modelId -ne "") {
    Add-Result "P6" "engine model id" $true ("model=$modelId")
    try {
        $hc2 = New-Object System.Net.Http.HttpClient
        $hc2.Timeout = [TimeSpan]::FromSeconds(180)
        # n_predict=512 keeps the decode phase several seconds long at ~90
        # tok/s, so the polling loop below reliably samples the decoding
        # state (a 128-token generation can finish between two polls).
        $genBody = '{"model":"' + $modelId + '","messages":[{"role":"user","content":"Reply with exactly one word: pong"}],"stream":false,"n_predict":512}'
        $sc = New-Object System.Net.Http.StringContent($genBody, [System.Text.Encoding]::UTF8, "application/json")
        $genTask = $hc2.PostAsync("$Engine/v1/chat/completions", $sc)

        $maxDecode = 0.0; $sawPositive = $false
        $tpMaxCount = $tpBeforeCount; $tpGrew = $false
        $statesSeen = @{}
        $swGen = [Diagnostics.Stopwatch]::StartNew()
        while (-not $genTask.IsCompleted -and $swGen.Elapsed.TotalSeconds -lt 30) {
            Start-Sleep -Milliseconds 400
            try {
                $ov = Invoke-RestMethod "$Base/api/v1/overview" -TimeoutSec 3
                $dt = $ov.live.decode_tok_s
                if ($null -ne $dt) {
                    if ([double]$dt -gt $maxDecode) { $maxDecode = [double]$dt }
                    if ([double]$dt -gt 0) { $sawPositive = $true }
                }
                if ($ov.live.state) { $statesSeen[[string]$ov.live.state] = $true }
            } catch { }
            try {
                $tp = Invoke-RestMethod "$Base/api/v1/engine/throughput?window=1h" -TimeoutSec 3
                $pc = @($tp.points).Count
                if ($pc -gt $tpMaxCount) { $tpMaxCount = $pc }
                if ($pc -gt $tpBeforeCount) { $tpGrew = $true }
            } catch { }
        }
        $swGen.Stop()
        if (-not $genTask.Wait(120000)) { throw "generation did not finish in 120s" }
        $genResp = $genTask.Result
        $genText = ""
        if ($genResp.IsSuccessStatusCode) {
            $genText = $genResp.Content.ReadAsStringAsync().Result
        }
        $hc2.Dispose()
        Add-Result "P6" "engine generation completed" $genResp.IsSuccessStatusCode ("http=" + [int]$genResp.StatusCode + " genSec=" + [math]::Round($swGen.Elapsed.TotalSeconds, 1))

        # KPI: live decode_tok_s must have been observed > 0 during generation.
        Add-Result "P6" "live KPI decode_tok_s > 0 during gen" $sawPositive ("max_decode_tok_s=" + [math]::Round($maxDecode, 1) + " states=" + ($statesSeen.Keys -join ","))
        # Ring points: grew during the window AND stayed bounded.
        Add-Result "P6" "throughput ring points grew" $tpGrew ("before=$tpBeforeCount max_during=$tpMaxCount")
        Add-Result "P6" "throughput ring bounded" ($tpMaxCount -le 4096) ("max_during=$tpMaxCount (bound 4096)")

        # The request lands in today's stats (collector polls the engine).
        $recorded = $false
        $swRec = [Diagnostics.Stopwatch]::StartNew()
        while ($swRec.Elapsed.TotalSeconds -lt 25) {
            try {
                $ov = Invoke-RestMethod "$Base/api/v1/overview" -TimeoutSec 3
                if ([int64]$ov.today.request_count -gt $todayReqBefore) { $recorded = $true; $ovAfter = $ov; break }
            } catch { }
            Start-Sleep -Milliseconds 700
        }
        $swRec.Stop()
        $deltaReq = 0
        if ($recorded) { $deltaReq = [int64]$ovAfter.today.request_count - $todayReqBefore }
        Add-Result "P6" "request recorded into today stats" $recorded ("request_count delta=+" + $deltaReq + " (>=1 expected; more if the engine served others)")

        # Engine request ring: bounded (<=12) and holds a finished recent entry.
        $ring = Get-Json "$Base/api/v1/engine/requests"
        $items = @($ring.items)
        $recent = $false
        $cutoff = [DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() - 300000
        foreach ($it in $items) {
            if ($null -ne $it.finished_at -and [int64]$it.started_at -ge $cutoff) { $recent = $true; break }
        }
        Add-Result "P6" "engine request ring bounded+recent" (($items.Count -le 12) -and $recent) ("items=" + $items.Count + " recent_finished=$recent")
    } catch { Add-Result "P6" "throughput drive" $false $_.Exception.Message }
}

# ---------------------------------------------------------------------------
# P7: AFTER snapshot - historical days identical, originals untouched.
# ---------------------------------------------------------------------------
Start-Sleep -Seconds 2  # let the last collector tick land
$after = Get-DailyDays $Base
$histDiff = @()
$todayDeltaReq = 0; $todayDeltaTok = 0
foreach ($k in $before.Keys) {
    if ($k -eq $todayStr) { continue }
    $b = $before[$k]; $a = $after[$k]
    if ($null -eq $a) { $histDiff += "$k missing-after"; continue }
    if ($a.req -ne $b.req -or $a.tok -ne $b.tok) { $histDiff += ("$k req {0}->{1} tok {2}->{3}" -f $b.req, $a.req, $b.tok, $a.tok) }
}
foreach ($k in $after.Keys) { if (-not $before.ContainsKey($k) -and $k -ne $todayStr) { $histDiff += "$k new-after" } }
$bToday = @{ req = [int64]0; tok = [int64]0 }
$aToday = @{ req = [int64]0; tok = [int64]0 }
if ($before.ContainsKey($todayStr)) { $bToday = $before[$todayStr] }
if ($after.ContainsKey($todayStr)) { $aToday = $after[$todayStr] }
$todayDeltaReq = $aToday.req - $bToday.req
$todayDeltaTok = $aToday.tok - $bToday.tok
Add-Result "P7" "historical daily_usage unchanged" ($histDiff.Count -eq 0) ($(if ($histDiff.Count -eq 0) { "all days identical" } else { $histDiff -join "; " }))
Add-Result "P7" "today may only grow" ($todayDeltaReq -ge 0 -and $todayDeltaTok -ge 0) ("delta req=+$todayDeltaReq tok=+$todayDeltaTok")

$hashDiff = @()
foreach ($f in $script:OrigHashes.Keys) {
    $p = Join-Path $userData $f
    $now = (Get-FileHash $p -Algorithm SHA256).Hash
    if ($now -ne $script:OrigHashes[$f]) { $hashDiff += $f }
}
Add-Result "P7" "user originals hash-identical" ($hashDiff.Count -eq 0) ($(if ($hashDiff.Count -eq 0) { ($script:OrigHashes.Keys -join ",") + " unchanged" } else { "CHANGED: " + ($hashDiff -join ",") }))

# ---------------------------------------------------------------------------
# P8: SSE diagnostics counters reflect the P4 client.
# ---------------------------------------------------------------------------
try {
    $sd = Get-Json "$Base/api/v1/debug/sse"
    Add-Result "P8" "debug/sse counters" ([int64]$sd.connections_total -ge 1) ("clients=" + $sd.clients + " connections_total=" + $sd.connections_total + " dropped=" + $sd.dropped_frames)
} catch { Add-Result "P8" "debug/sse counters" $false $_.Exception.Message }

# ---------------------------------------------------------------------------
# P9: teardown - WM_QUERYENDSESSION -> tray; exit 0 + port released.
# ---------------------------------------------------------------------------
Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public class TMR3Ver32 {
  [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr hWnd, uint msg, IntPtr wParam, IntPtr lParam);
  [DllImport("user32.dll")] public static extern int GetClassName(IntPtr hWnd, System.Text.StringBuilder buf, int max);
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint pid);
  [DllImport("user32.dll")] public static extern bool EnumWindows(EnumWindowsProc cb, IntPtr lParam);
  public delegate bool EnumWindowsProc(IntPtr hWnd, IntPtr lParam);
}
"@
$trayHwnd = [IntPtr]::Zero
for ($w = 0; $w -lt 10; $w++) {
    $script:FoundHwnd = [IntPtr]::Zero
    $cb = [TMR3Ver32+EnumWindowsProc]{
        param($hWnd, $lParam)
        $sb = New-Object System.Text.StringBuilder 256
        [void][TMR3Ver32]::GetClassName($hWnd, $sb, 256)
        if ($sb.ToString() -eq "TokenMonitorTrayWindow") {
            $p2 = 0
            [void][TMR3Ver32]::GetWindowThreadProcessId($hWnd, [ref]$p2)
            if ($p2 -eq $appPid) { $script:FoundHwnd = $hWnd; return $false }
        }
        return $true
    }
    [void][TMR3Ver32]::EnumWindows($cb, [IntPtr]::Zero)
    $trayHwnd = $script:FoundHwnd
    if ($trayHwnd -ne [IntPtr]::Zero) { break }
    Start-Sleep -Milliseconds 500
}
if ($trayHwnd -ne [IntPtr]::Zero) {
    [void][TMR3Ver32]::PostMessage($trayHwnd, 0x0011, [IntPtr]::Zero, [IntPtr]::Zero)  # WM_QUERYENDSESSION
}
$exited = $false
$swT = [Diagnostics.Stopwatch]::StartNew()
while ($swT.Elapsed.TotalSeconds -lt 30) {
    $exited = $proc.WaitForExit(1000)
    if ($exited) { break }
}
$swT.Stop()
$proc.Refresh()
$fileCode = -1; $fileReason = ""
if (Test-Path $exitFile) {
    $fileReason = (Get-Content $exitFile -Raw).Trim()
    $m = [regex]::Match($fileReason, '^(\d+)')
    if ($m.Success) { $fileCode = [int]$m.Groups[1].Value }
}
Start-Sleep -Milliseconds 300
$portClosed = -not [bool](Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue)
Add-Result "P9" "teardown exit 0 + port released" ($exited -and $fileCode -eq 0 -and $portClosed) ("exited=$exited fileCode=$fileCode reason=[$fileReason] portClosed=$portClosed waitMs=" + [math]::Round($swT.Elapsed.TotalMilliseconds))

# ---------------------------------------------------------------------------
# Report.
# ---------------------------------------------------------------------------
$pass = @($script:Results | Where-Object { $_.pass }).Count
$fail = @($script:Results | Where-Object { -not $_.pass }).Count
Log ("RESULT: {0} passed, {1} failed, {2} total" -f $pass, $fail, $script:Results.Count)
if ($fail -gt 0) {
    Log "FAILED CHECKS:"
    foreach ($r in $script:Results) { if (-not $r.pass) { Log ("  [{0}] {1}: {2}" -f $r.phase, $r.check, $r.detail) } }
}
($script:Results | ConvertTo-Json -Depth 4) | Out-File (Join-Path $OutDir "verify-report.json") -Encoding utf8
Log ("report: " + (Join-Path $OutDir "verify-report.json"))
exit $(if ($fail -eq 0) { 0 } else { 1 })
