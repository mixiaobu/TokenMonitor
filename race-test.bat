@echo off
rem race-test.bat — run `go test -race ...` with the MSVC toolchain wired up.
rem CGO_ENABLED defaults to 0 here (no C compiler on PATH), but -race requires cgo.
rem This script imports the VS2022/18 BuildTools x64 environment, flips CGO on,
rem and forwards all args to `go test -race`.
rem Usage:  race-test.bat -run TestXxx -count=1 ./internal/...
call "C:\Program Files\Microsoft Visual Studio\18\Community\VC\Auxiliary\Build\vcvars64.bat" >nul 2>&1
if errorlevel 1 (
    echo [race-test] vcvars64.bat failed - is Visual Studio / Build Tools installed? >&2
    exit /b 1
)
set CGO_ENABLED=1
set "PATH=D:\go\bin;C:\Users\mixiaobu\go\bin;%PATH%"
go env CGO_ENABLED | findstr /x "1" >nul || (echo [race-test] CGO_ENABLED did not become 1 >&2 & exit /b 1)
go test -race %*