# ---------------------------------------------------------------------------
# race-env.ps1 — run `go` with a race-capable toolchain on this machine.
#
# WHY a wrapper is needed (investigated 2026-12-29, go1.27.5 windows/amd64):
#   `go test -race` on windows/amd64 needs cgo (runtime/race/race.go does
#   `import "C"`; the race runtime itself is the PREBUILT
#   runtime/race/internal/amd64v1/race_windows.syso, so no race C is compiled).
#   But cgo feeds the C compiler gcc-style flags — runtime/cgo/cgo.go:26 has an
#   unconditional `#cgo CFLAGS: -Wall -Werror -fno-stack-protector
#   -Wdeclaration-after-statement` plus `-std=gnu90` — and cmd/go does NOT
#   translate them for MSVC.
#
#   * MSVC cl.exe (VS18 19.51 / VS2022 BuildTools 14.44, via vcvars64.bat):
#       FAILS. cl parses "-Werror" as /Werror -> "cl: 命令行 error D8021 :
#       无效的数值参数"/Werror"" — breaks even `CGO_ENABLED=1 CC=cl go build
#       runtime/cgo` without -race. A flag-filtering cl wrapper was tried and
#       abandoned: cmd.exe additionally splits batch args on "=" (a batch
#       invoked as `x.bat -std=gnu90` sees %1="-std", %2="gnu90"), and the
#       remaining gcc-isms (-dM probes, -m64, -O2 semantics) keep diverging.
#   * zig cc 0.17.1: compiles but FAILS TO LINK the race runtime —
#       "lld-link: error: undefined symbol: WaitOnAddress / WakeByAddressSingle"
#       (zig's default mingw libs lack the api-ms-win-core-synch-l1-2-0 API set).
#   * MinGW-w64 gcc (winget BrechtSanders.WinLibs.POSIX.UCRT, GCC 16.2.0):
#       WORKS end-to-end — compiles runtime/cgo and links WaitOnAddress etc.
#       This is what this script sets up: CGO_ENABLED=1, CC=gcc.
#
# USAGE (args are forwarded to `go`; -race is added if not already present;
# a leading `test` verb is added when the first arg is not a go verb):
#   pwsh -File scripts\race-env.ps1 ./internal/collector/... -count=1
#   pwsh -File scripts\race-env.ps1 test -race ./internal/storage -count=3
#
# NOTE: this only changes the environment of the child `go` process — no
# global PATH / goenv / system config is touched.
# ---------------------------------------------------------------------------
param(
    [Parameter(ValueFromRemainingArguments = $true)]
    [string[]]$GoArgs = @()
)

$ErrorActionPreference = "Stop"

# --- locate mingw gcc: PATH first, then the winget install dir ---------------
$gcc = $null
$cmd = Get-Command gcc.exe -ErrorAction SilentlyContinue
if ($cmd) {
    $gcc = $cmd.Source
} else {
    $cand = Get-ChildItem "$env:LOCALAPPDATA\Microsoft\WinGet\Packages\*WinLibs*\mingw64\bin\gcc.exe" -ErrorAction SilentlyContinue |
        Select-Object -First 1
    if ($cand) {
        $env:Path = (Split-Path $cand.FullName) + ";" + $env:Path
        $gcc = $cand.FullName
    }
}
if (-not $gcc) {
    Write-Error @"
mingw gcc not found. Install one, e.g.:
  winget install BrechtSanders.WinLibs.POSIX.UCRT
(or put any MinGW-w64 / TDM-GCC bin dir on PATH and re-run).
MSVC cl.exe and zig cc do NOT work for -race on this Go toolchain — see the
header comment of this script for the evidence.
"@
    exit 2
}

# --- make sure the go toolchain itself is reachable (off-PATH on this box) ---
if (-not (Get-Command go.exe -ErrorAction SilentlyContinue)) {
    foreach ($p in @("D:\go\bin", "$env:USERPROFILE\go\bin")) {
        if (Test-Path "$p\go.exe") { $env:Path = "$p;" + $env:Path; break }
    }
}

# --- race environment (child-process only) -----------------------------------
$env:CGO_ENABLED = "1"
$env:CC = "gcc"

if ($GoArgs.Count -eq 0 -or @("test", "build", "vet", "run", "list") -notcontains $GoArgs[0]) {
    $GoArgs = @("test") + $GoArgs
}
if ($GoArgs -notcontains "-race") { $GoArgs += "-race" } # append AFTER the verb: `go -race test` is invalid

Write-Host "race-env: gcc=$gcc CGO_ENABLED=1 CC=gcc"
Write-Host "race-env: go $($GoArgs -join ' ')"
& go.exe @GoArgs
$code = $LASTEXITCODE
Write-Host "race-env: go exit=$code"
exit $code