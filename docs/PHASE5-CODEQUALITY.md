# Phase 5 代码质量审计基线(lead,集成前快照)

> 审计时间:2026-12-29 08:26(+08:00)。这是**集成前**基线;6 个子代理改完后会重跑 staticcheck/vet 并以集成结果为准。
> 工具:go vet(go1.27.5)、staticcheck 2026.2.2(支持 Go 1.27 export v5)、ripgrep。

## 静态检查结论
- `go vet ./...` → **EXIT=0,零警告**。
- `staticcheck ./...`(2026.2.2)→ 12 项 U1000(未用代码),无其他类别(SA/S/QF)告警。
- Go 源码无 TODO/FIXME/HACK/XXX(唯一 "deprecated" 注释是 `nvml.go:235` 合法的 legacy 字段说明)。
- `frontend/src` 全量 grep `console.(log|debug|info|warn|error)` → **0 命中**(干净;之前的命中全在 node_modules)。

## staticcheck 未用清单(12 项)
### 生产代码(6 项)——集成时清理,注意文件所有权
| 位置 | 项 | 判断 | 归属 |
|---|---|---|---|
| internal/api/netcache.go:90 | `(*netCache).invalidate` | **疑似待接线而非死代码**:注释言明「settings that affect addresses changed」时丢弃快照,但从未被调——与「端口/地址改动需重启」现状一致。Agent C/E 做设置热更/重新监听时**应接线**(改地址后 invalidate),否则删。 | C(api) |
| internal/collector/basalt/mapping.go:263 | `inputTokS` | 「§3 输入速度」计算,未被引用(疑被降级/未接线功能)。 | A(basalt) |
| internal/collector/basalt/mapping.go:518 | `consoleStatsDoc`(type) | §3.17 控制台统计能力判定载体,未用。 | A |
| internal/collector/basalt/mapping.go:533 | `consoleStatsEnabled` | §3.17 一次性能力判定,未用。 | A |
| internal/collector/basalt/reconnect.go:111 | `newConnTracker` | 「starts in StateConnecting」,未用(疑被其他连接跟踪取代)。 | A |
| internal/collector/hardware/history.go:43 | `retainT`(field) | 未用字段。 | E(hardware) |

### 测试代码(6 项)——安全删除(测试重构后遗留的 helper)
- internal/collector/basalt/fakeengine_test.go:58 `strictAuth`(field)
- internal/collector/basalt/fixtures_test.go:355 `lastTimings` / :374 `epochAt`
- internal/collector/basalt/harness_test.go:230 `findRequest` / :314 `driveHits`
- internal/collector/basalt/metrics/throughput_test.go:11 `eps`(const)

## 诊断工具(非死代码,保留)
- `lattest.go`(根目录,`//go:build ignore`):契约 §八 接口延迟实测脚本(P50/P95/MAX,单/三/五并发),`go run lattest.go [baseURL]`。**不进生产二进制**(build ignore),是 Agent C 做 HTTP 基准(任务⑩)的现成工具,保留。

## 集成时待办(本审计触发)
1. 代理改完后重跑 `staticcheck ./...`,确认上述未用项已被代理使用/删除,清理剩余项。
2. `netcache.invalidate`:与 C/E 确认是接线(设置改动→invalidate)还是删除。
3. pprof/诊断路由:确认正式版不注册(任务⑮)——集成时核 server.go 路由表。

## race 检测器工具链(2026-12-29 勘察+验证)
**结论:本机 `-race` 必须用 mingw gcc;MSVC 与 zig 均不可用。** 默认 `go env CGO_ENABLED`=0,而 `-race` 需 cgo→必须 CGO_ENABLED=1 + C 编译器。系统原无 gcc/clang/zig,仅 MSVC。

| 工具链 | 结果 | 原因 |
|---|---|---|
| MSVC cl.exe 19.51 | ❌ | Go cgo 传 gcc 风格 flags 不翻译,cl 把 `-Werror` 读成 `/W`+`error`→`D8021 无效的数值参数"/Werror"`(根本 incompat) |
| zig 0.17.1(winget) | ❌ | 编译过但链接败:`undefined symbol: WaitOnAddress`/`WakeByAddressSingle`(zig 默认库 `-lmingw32 -lmingwex -lkernel32` 不含 `api-ms-win-core-synch-l1-2-0` 的这些符号) |
| **mingw gcc 16.2.0** | ✅ | winget `BrechtSanders.WinLibs.POSIX.UCRT`;真 mingw-w64 libkernel32 含 WaitOnAddress。隔离子包 `go test -race -v`(TestAdd+TestConcurrent 并发)全 PASS |

**可用配方**(PowerShell,已发 Agent A):
```
$env:Path = "C:\Users\mixiaobu\AppData\Local\Microsoft\WinGet\Packages\BrechtSanders.WinLibs.POSIX.UCRT_Microsoft.Winget.Source_8wekyb3d8bbwe\mingw64\bin;D:\go\bin;C:\Users\mixiaobu\go\bin;" + $env:Path
$env:CGO_ENABLED = "1"
$env:CC = "gcc"
go test -race -run ... -count=... ./internal/...
```
- vcvars64(MSVC,供 wails/cgo-MSVC 其他用途):`C:\Program Files\Microsoft Visual Studio\18\Community\VC\Auxiliary\Build\vcvars64.bat`。
- `TokenMonitor\race-test.bat` 有 LF 行尾 bug(cmd 解析错),弃用,用上面 PS 内联。
- 注意:race 只影响 `go test -race`;`wails build`/`go build` 交付仍用默认 CGO_ENABLED=0(Wails v2 Windows 走 WebView2 syscall,无需 cgo)。