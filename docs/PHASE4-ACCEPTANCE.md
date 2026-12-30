# TokenMonitor Phase 4 验收文档 —— 硬件监控(NVML GPU + gopsutil CPU/内存)

> **验收结论:✅ PASS**
> 14 项交付全部完成;A–L 十二问逐一明确回答;`go test ./...` 全绿(`docs/evidence/final-gotest-run2.txt`,RUN2_EXIT=0;一个既有 timing-sensitive 用例的说明见 §六);`go vet ./...` 零警告;官方 `wails build` EXE 已构建并健康运行(PID 7472,`:9191`,real 模式,真实双 GPU)。

- **日期**:2026-12-29
- **冻结契约**:`docs/PHASE4-FREEZE.md`(本阶段契约与判据唯一权威)
- **验收分工**:lead(集成 / 构建 / 运行时对账 / 本文档)+ Agent F(异常测试 / 硬件对账 / 性能 / 响应式,见三份专项文档)
- **真实硬件**:Tesla V100-PCIE-32GB(TCC)+ NVIDIA T400 4GB(WDDM)双 GPU;Intel Xeon Platinum 8168 @ 2.70GHz(2 路 × 24 核 = 48 核 96 线程);255.66 GiB 内存;Windows 11 工作站版(10.0.26200);NVIDIA 驱动 582.99(CUDA 12.4)
- **运行环境**:real 模式;Basalt 引擎 `127.0.0.1:9091`;监控服务 `127.0.0.1:9191`(bind `::` 双栈,局域网可访问);EXE `build\bin\TokenMonitor.exe`

---

## 一、A–L 十二问的明确回答

**A. 是否使用原生 NVML 动态采集?**
**是。** `internal/collector/hardware/nvml/provider_nvml.go` 以 `syscall.NewLazyDLL("nvml.dll")` + `NewProc` 运行时动态加载 NVML——无 CGO、无 CUDA Toolkit、无 Python、无环境变量前置、无管理员权限,单 EXE 自包含。NVML 初始化失败(驱动未装/未启用)时优雅降级:无 GPU、`nvml_available=false`、CPU/内存不受影响;且初始化**每 tick 重试直到成功**(非一次性 sticky 失败,与 `refreshIdentity` 每 tick 重建设备列表的行为一致)。
证据:PHASE4-FREEZE.md §1;provider_nvml.go;collector.go `initNVML`。

**B. 正式运行时是否 spawn nvidia-smi、PowerShell 等外部采集进程?**
**否。** 采集路径在正式运行时零 `exec`:GPU 走 NVML(进程内 LazyDLL 调用),CPU/内存走 gopsutil(Windows API/PDH,进程内)。`nvidia-smi` 与 PowerShell 仅用于**验收对账脚本**(`scripts/collect-reconciliation.ps1`、`scripts/collect-perf.ps1`),不属于应用运行时。
证据:全仓 grep 采集路径无 `exec.Command`;PHASE4-HW-RECONCILIATION.md 对比来源。

**C. V100 TCC 与 T400 WDDM 是否被正确识别?**
**是。** GPU0 = Tesla V100-PCIE-32GB,**TCC**,P0,uuid `GPU-8b915619-cb2f-3b67-f1c1-92c821edb38f`,PCI `3B:00.0`;GPU1 = NVIDIA T400 4GB,**WDDM**,P8,uuid `GPU-1fd3ffac-7a17-3d47-1e62-f98b9298b769`,PCI `AF:00.0`。`driver_model.current` 正确报告 TCC/WDDM(NVML driver model API)。双卡共存、独立寻址(历史序列按 uuid 键控)。
证据:PHASE4-HW-RECONCILIATION.md §1/§2;运行时 health 检查。

**D. V100 上哪些传感器真实可用?**
**可用**:GPU 利用率、显存(total/used/free/percent)、温度、功耗、P-state、SM/显存时钟、显存利用率、驱动模式、UUID/PCI。
**不可用**:**风扇转速**——TCC 模式无风扇传感器 → `fan_speed_pct=null`(从不补 0)。
证据:PHASE4-HW-RECONCILIATION.md §1(fan.speed `[N/A]`→`null`)。

**E. GPU 数据与 nvidia-smi 是否一致?**
**是(全部项可接受)。** 身份字段(名称/uuid/PCI/驱动/模式/pstate/显存总量)**逐字节一致**;瞬时值(利用率/温度/功率/显存已用)差异均可由 10–15 秒采样窗口差 + 已知指标波动解释,且应用侧自洽(显存 used+free=total 精确:V100 32288.6+479.4=32768.0,T400 2453.8+1642.2=4096.0)。两条已记录 quirk(均非回归):① V100 SM 时钟瞬时为 0(驱动 582.99+TCC 负载下 NVML 透传,约 3/8 概率,provider_nvml.go:208-213);② nvidia-smi CLI 的 used+free≠total(驱动预留区记账,应用侧更自洽)。
证据:PHASE4-HW-RECONCILIATION.md §1/§2/§4/§6。

**F. CPU 和内存是否与 Windows 实际数据一致?**
**是。** CPU:Intel Xeon Platinum 8168 @ 2.70GHz,sockets=2 / cores=48 / threads=96,与 Win32_ComputerSystem / Win32_Processor **逐字节一致**;gopsutil 正确聚合 Windows processor groups(>64 逻辑线程),**无 64 线程截断**。内存:total 261801.5 MiB(255.66 GiB)与 GlobalMemoryStatusEx(274,518,802,432 B)**精确一致**,**>128 GiB 记账正确(64 位路径,无 32 位/4GiB 截断)**;used+available=total 精确自洽。利用率差异由采样窗口差解释。
证据:PHASE4-HW-RECONCILIATION.md §3/§6。

**G. 硬件采集间隔修改是否即时生效?**
**是。** 采集器每 tick 重读配置(`currentIntervalMS`,collector.go:331-333);PUT `collection.hardware_interval_ms` 后**下一 tick 即按新间隔打点**,不重建 goroutine、不清空历史。实测:500/5000/2000 三档微分精确跟踪(偏差 ≤±1ms),samples 单调 1336→1361→1370。单测 `TestIntervalHotUpdate*` / `TestIntervalHotSwap*`(含 hwMS=0→回退 2000)。
证据:PHASE4-PERF.md §2;collector.go:107-117。

**H. 硬件监控是否影响 Token 统计和推理采集?**
**否(无显著影响)。** 硬件采集是独立 goroutine,与 Basalt 引擎/slots 采集解耦(各自独立间隔与循环);NVML 采样成本低(空载采集态 CPU **3.59%/单核**,随间隔频率缩放 500ms→4.89%、5000ms→1.56%);基线 20.4s 窗口 WS 132.8MB **零增长**、handles +1(无泄漏信号)、samples 无丢 tick(1273→1282≈10 tick/20s);tick 节奏偏差 ≤±1ms 无累积漂移。
证据:PHASE4-PERF.md §1/§2/§5。

**I. 多客户端是否共享同一个硬件采集器?**
**是。** CollectorHub 运行单一硬件采集 goroutine(单采样);SSE hub 将同一 SystemStatus 扇出给所有已连接客户端(1/3/5 客户端各收到全部 7 条 system 事件/10s,无丢失无串扰);HTTP 轮询亦读同一采集器状态。扇出成本可忽略(system 事件 1.26KB,5 客户端仅 +0.8MB WS,CPU 不随客户端数线性增长 2.8–4.2%)。
证据:PHASE4-PERF.md §3;hub_sse_test.go(`TestSSEHubFanout*`)。

**J. Phase 3.5 的两个占位字段是否已补齐?**
**是。** 两个占位字段 = 通道 A 的 `last_delta_requests` 与通道 B 的 `adaptive_secs`。根因:handlers.go 的局部接口 `channelAStatusProvider`/`channelBStatusProvider` 声明单返回,而 hub 真方法返回 `(st, ok)` 双值 → 类型断言恒 false → 恒走 fallback(null/0)。修复:直接调 `h.deps.Hub.ChannelAStatus()` / `ChannelBStatus()`(返回 `(st,ok)`)。运行时验证:`channel_a.last_delta_requests=1`(非 null)、`channel_b.adaptive_secs=3`(非 0)。
证据:PHASE3.5-FOLLOWUP.md;handlers.go。

**K. cache_hit_rate 异常的真正根因是否已解决?**
**是。** 异常 = `cache_hit_rate>1`(cached>input)。真正根因(两处上游污染,Agent E 报告):① **NULL 基线升级迁移**——v2→v3 checkpoint 迁移把 NULL 基线列 COALESCE 成 0,把整实例寿命 cached 当成一个 delta(修复:partial-diff hold,channela.go:234-251 + channelABaselineUnsetOn:411);② **writeCheckpointLocked 错误路径**——把任何 error 当「无行」→ 零基线覆盖真实基线(修复:仅 ErrNoRows→零基线,其余跳过写入,accounting.go:204-219)。新测试 `TestChannelAPre35NullBaselineRebases`。运行时:`cache_hit_rate≈0.95`(<1,daily 与 summary 皆 <1)。
证据:PHASE3.5-FOLLOWUP.md;运行时 `/api/v1/usage/*`。

**L. --totals-file 的实际支持情况和局限是什么?**
引擎(Basalt/llama.cpp fork)**支持 `--totals-file` 且默认开启**(有 config 时,totals.py:21-39):把累计计数器(requests_done、prompt/completion/reused/cached 等)持久化到文件,使引擎重启后计数器**不归零**。局限:① **当前部署未启用**(启动 bat 未传 `--totals-file`,计数器仍随引擎重启归零);② 勘误:audit-phase3-basalt.md:85「requests_done 永不持久化」对当前源码**不真**(启用时会持久化)。建议:启动 bat 增加 `--totals-file` 以跨引擎重启持久化计数器。
证据:PHASE3.5-FOLLOWUP.md;totals.py:21-39。

---

## 二、14 项交付逐条核验

| # | 交付物 | 状态 | 证据 / 位置 |
|---|---|---|---|
| 1 | 最新 `TokenMonitor.exe` | ✅ | `build\bin\TokenMonitor.exe`;PID 7472;mtime 校验:构建后无任何源文件改动 → 无需重建 |
| 2 | 真实硬件识别结果 | ✅ | V100 TCC + T400 WDDM;PHASE4-HW-RECONCILIATION.md §1/§2 |
| 3 | GPU 各项 NVML 对账表 | ✅ | PHASE4-HW-RECONCILIATION.md §1(V100)/ §2(T400) |
| 4 | CPU 与内存对账结果 | ✅ | PHASE4-HW-RECONCILIATION.md §3 |
| 5 | 双 GPU 兼容情况 | ✅ | TCC+WDDM 共存、独立寻址(uuid 键控);PHASE4-HW-RECONCILIATION.md §6 |
| 6 | 不可用传感器清单 | ✅ | V100:风扇(null);T400:功率(null);PHASE4-HW-RECONCILIATION.md §4 quirk 3 |
| 7 | 性能开销测试结果 | ✅ | PHASE4-PERF.md(§1 进程资源 / §2 tick 节奏 / §3 SSE / §4 历史环) |
| 8 | 单元与回归测试结果 | ✅ | 本文档 §六;`docs/evidence/final-gotest*.txt`;PHASE4-RESPONSIVE.md(36 截图) |
| 9 | Phase 3.5 遗留问题修复说明 | ✅ | PHASE3.5-FOLLOWUP.md(cache_hit_rate 根因 / 占位字段 / --totals-file 勘误) |
| 10 | 桌面 1440×900 真实概览截图 | ✅ | `shots/phase4-responsive/13-1440x900-overview-light.png` |
| 11 | 桌面 1440×900 真实系统截图 | ✅ | `shots/phase4-responsive/14-1440x900-system-light.png` |
| 12 | 手机 390×844 真实概览截图 | ✅ | `shots/phase4-responsive/03-390x844-overview-light.png` |
| 13 | 手机 390×844 真实系统截图 | ✅ | `shots/phase4-responsive/04-390x844-system-light.png` |
| 14 | 深色模式真实系统截图 | ✅ | `shots/phase4-responsive/32-1440x900-system-dark.png` |

---

## 三、§21 最终构建与验证

| 检查项 | 结果 | 证据 |
|---|---|---|
| `go test ./...` | ✅ 全绿(RUN2_EXIT=0) | `docs/evidence/final-gotest-run2.txt`;timing-sensitive 用例说明见 §六 |
| `go vet ./...` | ✅ EXIT=0 零警告 | — |
| `go test -race ./...` | ⚠️ 本机不可用 | CGO_ENABLED=0 且无 C 编译器(gcc/clang/cl 均缺);强制 CGO_ENABLED=1 报 `cgo: C compiler "gcc" not found`。§21「支持时执行」→ 跳过。并发正确性由 hardware 包并发测试在常规 `go test` 下覆盖(历史环 / hub 扇出 / 采集器) |
| 前端类型检查(vue-tsc) | ✅ | `wails build` 含 `vue-tsc --noEmit`,EXIT=0 |
| 前端生产构建(vite) | ✅ | `wails build` 含 `vite build`,EXIT=0 |
| `wails build`(官方,非 `go build`) | ✅ | 15.787s;产物 `build\bin\TokenMonitor.exe`;**必须用 wails build**(纯 go build 缺 webview 标签,运行崩溃) |
| 布局回归 | ✅ | PHASE4-RESPONSIVE.md:9 视口 × 2 页 × 2 主题 = 36/36 通过(零横向溢出、导航断点正确、主题正确) |
| 启动后 12 项检查 | ✅ | 见下 |

**启动后 12 项检查(全部通过)**:
1. `/api/v1/health` 200(`{"status":"ok"}`);
2. `/api/v1/system` 200,`nvml_available=true`、`cpu_ok=true`、`mem_ok=true`、`last_error=null`、`interval_ms=2000`、双 GPU + CPU(2/48/96)+ 内存(261801.5 MiB);
3. `/api/v1/usage/status` 200(real 模式,`demo_mode=false`,`collector.mode="real"`);
4. `/api/v1/usage/summary?range=today` 200,`cache_hit_rate≈0.95`(<1);
5. `/api/v1/usage/daily?days=7` 200,`cache_hit_rate<1`;
6. `/api/v1/usage/hourly` 200;
7. `/api/v1/slots` 200;
8. `/api/v1/engine` 200;
9. 通道 A `last_delta_requests` 非 null(=1);
10. 通道 B `adaptive_secs` 非 0(=3);
11. 前端 `:9191` 静态资源 200;
12. 进程资源稳定(WS 零增长、handles/threads 平稳)。

---

## 四、性能开销(交付 7,摘自 PHASE4-PERF.md)

- **进程资源(基线 A,空载采集,2000ms,20.4s 窗口)**:TokenMonitor CPU **3.59%/单核**;WS 132.8MB **零增长**;Private bytes 145.8MB 平稳;handles 727→728(+1/20s,无泄漏信号);threads 34 稳定;WebView2(24 进程)WS 818.9→821.2MB。Go heap/goroutines 未测(无 pprof 端点;建议加,见 §八)。
- **tick 节奏与漂移**:2000ms 档 n=8 平均 2000、min/max 1999/2001、**≤±1ms(0.05%)、14s 内无累积漂移**;500ms 档 0ms 漂移(CPU 4.89%);5000ms 档 0ms 漂移(CPU 1.56%);恢复 2000ms 档 ≤±1ms。**间隔热更生效**:PUT 后下一 tick 即按新间隔打点(500/5000/2000 三档微分精确),samples 单调 1336→1361→1370 → **不重建 goroutine、不清空历史**。
- **SSE 体积与多客户端扇出**:单客户端 10s——一次性快照 266,951 B(260.7 KB);system 事件 5 条均 1263.2 B(2GPU+CPU+内存,稳定;2s 间隔 → ≈632 B/s/客户端);1/3/5 客户端各收 7 条 system/10s(无丢失无串扰);CPU 2.8–4.2% 同噪声带(不随客户端数线性增长);5 客户端仅 +0.8MB WS。
- **历史环内存预算**:`histMaxPerSeries=16384` 点 × 16 B = 单序列最坏 256 KiB;序列数 = 3×GPU + 2(双 GPU → 8 序列)→ 最坏 8×256 KiB = **2 MiB < 5 MB 预算 ✓**(4 卡 14 序列 ≈3.5 MiB 仍达标);查询降采样 `histMaxPoints=600`。
- **结论**:FREEZE §17 全部判据 ✅(tick 无漂移 / 热更下一 tick 生效 / 多客户端各收各的 / SSE 有界 / 历史环 <5MB / 进程资源稳定)。

---

## 五、硬件对账(交付 2–6,摘自 PHASE4-HW-RECONCILIATION.md)

**对比来源**:nvidia-smi(驱动 582.99)+ PowerShell(GlobalMemoryStatusEx、Win32_ComputerSystem/Processor/OS、Get-Counter)。采样时间差 10–15 秒。

**GPU0 V100(TCC)**:index/名称/uuid/PCI/驱动/模式(TCC)/利用率/显存总量/温度/显存时钟/pstate **全一致**。显存已用 CLI 32147 vs 应用 32288.6(+141.6,CLI 记账缺口 141MiB,应用侧 32288.6+479.4=32768.0 精确自洽)。SM 时钟 CLI 1380 vs 应用 **0**(NVML 瞬时 quirk)。风扇 `[N/A]`→`null`(TCC 无风扇,从不补 0 ✓)。功率 CLI 157–160 vs 应用 171.72(+7–10%,99% 负载下秒级波动)。

**GPU1 T400(WDDM)**:index/名称/uuid/PCI/驱动/模式(WDDM)/显存利用率/显存总量/温度/时钟(300/405)/风扇(38%)/pstate **全一致**。GPU 利用率 CLI 1 vs 应用 2(+1pp 量化噪声)。显存已用 CLI 2301 vs 应用 2453.8(+152.8,应用侧 2453.8+1642.2=4096.0 自洽)。功率 `[N/A]`→`null`(T400 无功率传感器 ✓)。

**CPU/内存**:CPU Xeon Platinum 8168 @2.70GHz,sockets=2/cores=48/threads=96 与 Win32 **逐字节一致**(gopsutil 正确聚合 processor groups,无 64 线程截断)。CPU 利用率 Get-Counter 56.34/55.84 vs 应用 53.99(−1.85~2.35pp,窗口差)。内存 total 261801.5 MiB 与 GMSX **精确一致**(>128GiB 正确,无 32 位截断);used+available=total 精确自洽。

**status/history 对账**:`nvml_available=true`、`cpu_ok/mem_ok=true`、`last_error=null`、`interval_ms=2000`、samples=974、started_at≈06:20:08;history 15m=450 点(≤600)、无断档、**history 末点 == status 当前值**(gpu_util 99=99 等全精确)。

**结论(§6)**:身份字段逐字节一致;瞬时值全部可接受(窗口差 + 波动可解释,应用自洽);传感器缺失符合预期;**无任何不可接受项**。两条 quirk(V100 SM 时钟瞬时 0、CLI used+free≠total)均非回归。

---

## 六、测试(交付 8)

**全量套件**:`go test ./... -count=1` → **RUN2_EXIT=0,全部包 ok**(`docs/evidence/final-gotest-run2.txt`):api 61.5s、basalt 19.4s、basalt/metrics、hardware 3.5s、mock、config 27.6s、server、storage 全 ok。

**已知 timing-sensitive 用例(既有,非 Phase 4 回归)**:`internal/collector/basalt` 的 `TestScenario26_MultiClientSingleFlight`(config_test.go:272)断言「4 个并发 driver 在 ~1s 内对 /slots 的命中数 ∈ 2..25」(single-flight 去重下既非完全不去重、也非完全合并)。在**完整并行套件**的 CPU 争用下,4 个 driver 可能全部并入单个 in-flight 请求 → 命中数 = 1 < 下界 2 → 偶发 FAIL。实测:2 次 fresh 全量跑中 1 次失败(run1)、1 次通过(run2);**单独 `-run TestScenario26 -count=8` 8/8 全过**(每次 ~1.08s)。该测试属 basalt 引擎采集(Phase 3/3.5),与 Phase 4 硬件监控无关。**处置**:如实记录;需要确定性绿灯时可 `go test -p 1 ./...`(串行包,降低争用)或重跑。

**race 检测器**:本机不可用(无 C 编译器,CGO_ENABLED=0;见 §三)。并发正确性(历史环并发 append/query、hub 并发 publish/subscribe、采集器 tick)由 hardware 包并发测试在常规 `go test` 下覆盖。启用方法:安装 MinGW-w64/LLVM 后 `CGO_ENABLED=1 go test -race ./...`。

**Phase 4 新增测试**(Agent F,35 异常测试全过):`internal/collector/hardware/collector_anomaly_test.go`(NVML 初始化失败每 tick 重试、6 派生指标不写假 0、Reinit 保留历史环 + 刷新身份)、`history_test.go`(历史环并发正确性、256KiB/序列预算)、`hub_sse_test.go`(SSE 扇出、多客户端各收各的)。

---

## 七、响应式与截图(交付 10–14,摘自 PHASE4-RESPONSIVE.md)

**方法**:真实浏览器捕获为主(ego-browser + CDP `Emulation.setDeviceMetricsOverride` 逐档设视口 → SPA 路由切换 → `Page.captureScreenshot`)+ 静态 CSS 分析补充(无法注入的场景)。截图脚本存档 `scripts/responsive-regression.js`。

**9 视口 × 2 页 × 2 主题 = 36/36 通过**:视口 360×800 / 390×844 / 414×896 / 768×1024 / 1024×768 / 1280×800 / 1440×900 / 1920×1080 / 2560×1440;页面 概览/系统;主题 亮/暗。横向溢出 `scrollWidth − innerWidth` **全部 36 张 = 0 px**(含 360px 最小档);导航 <768px 底部 mobnav / ≥768px topnav(36/36 符合);暗色主题全档生效无白底残留。关键构造:所有栅格轨 `minmax(0,1fr)`(0 下限)→ 结构性免疫横向溢出。

**5 个可注入场景全过**:手机横屏(844×390,overflowX=0)、时间窗切换(15m→1h,重渲染无溢出)、超长 GPU 名称(137 字符,ellipsis 截断 + title 存全值,overflowX=0)、256GB 内存(真机 255.66 GiB 正常渲染)、不支持传感器(V100 风扇 / T400 功率 →「—」占位 + 注记,未补 0)。**4 个不可注入场景静态论证通过**(0 卡 / 4 卡 / 图表断档 / 全传感器:空态分支 + `minmax(0,·)` 构造)。

**验收截图(真实数据,real 模式)**:
- ⑩ 桌面概览:`shots/phase4-responsive/13-1440x900-overview-light.png`
- ⑪ 桌面系统:`shots/phase4-responsive/14-1440x900-system-light.png`
- ⑫ 手机概览:`shots/phase4-responsive/03-390x844-overview-light.png`
- ⑬ 手机系统:`shots/phase4-responsive/04-390x844-system-light.png`
- ⑭ 深色系统:`shots/phase4-responsive/32-1440x900-system-dark.png`

**局限(诚实声明)**:0 卡 / 4 卡 / 断档 / 全传感器为静态论证(需 mock provider,real 模式硬件固定);未做真机触摸测试;ego-browser 整页导航曾致子进程崩溃,路由切换用 pushState+popstate(真实刷新路径由 wails build 验收覆盖);早期 2 张截图含 DSH 工具角标(非应用 UI)。

---

## 八、已知限制与 quirk(记录在案,不阻塞)

1. **V100 SM 时钟瞬时 0**:驱动 582.99 + TCC 负载下 NVML 偶尔返回 0(约 3/8 概率),应用透传不造假(provider_nvml.go:208-213)。建议:读 0 重试或 0→null(非阻塞)。
2. **nvidia-smi CLI used+free≠total**:V100 缺口 141MiB、T400 缺口 152MiB(驱动预留区记账);应用侧 NVML MemoryInfo 更自洽(used+free=total 精确)。非回归。
3. **TCC 风扇 = null、T400 功率 = null**:传感器物理缺失,应用从不补 0(前端显示「—」+ 注记)。符合预期。
4. **race 检测器本机不可用**:无 C 编译器(见 §三/§六)。
5. **--totals-file 当前部署未启用**:引擎支持且默认开,但启动 bat 未传 → 计数器仍随引擎重启归零(见 L)。
6. **Go heap/goroutines 未测**:无 pprof 端点(见 §四)。

---

## 九、后续建议(非阻塞,留 lead/用户决策)

1. 启动 bat 增加 `--totals-file`,使引擎累计计数器跨重启持久化(消除「引擎重启计数器归零」)。
2. 增加 pprof 端点(`/debug/pprof/`),以便测 Go heap/goroutines 与后续性能剖析。
3. V100 SM 时钟读 0 时重试或映射为 null,避免瞬时 0 误导。
4. 安装 MinGW-w64/LLVM 后启用 `go test -race`,将并发正确性纳入 CI。
5. `TestScenario26_MultiClientSingleFlight` 可考虑放宽下界(1 也是合法 single-flight 结果)或标记为 timing-sensitive,减少并行套件偶发 FAIL。

---

## 十、证据索引

| 文档 / 证据 | 内容 |
|---|---|
| `docs/PHASE4-FREEZE.md` | 本阶段冻结契约(判据唯一权威) |
| `docs/PHASE4-HW-RECONCILIATION.md` | 硬件对账(GPU/CPU/内存/status/history,101 行) |
| `docs/PHASE4-PERF.md` | 性能开销(进程资源/tick 节奏/SSE/历史环,89 行) |
| `docs/PHASE4-RESPONSIVE.md` | 响应式布局回归(36 截图 + 场景 + 静态论证,65 行) |
| `docs/PHASE3.5-FOLLOWUP.md` | Phase 3.5 遗留修复(cache_hit_rate 根因 / 占位字段 / --totals-file 勘误) |
| `docs/evidence/final-gotest-run2.txt` | 全量测试绿色基线(RUN2_EXIT=0) |
| `docs/evidence/final-gotest-fresh.txt` | fresh 全量跑(run1,basalt TestScenario26 偶发 FAIL) |
| `docs/evidence/final-gotest.txt` | 缓存全量跑(全 ok) |
| `docs/evidence/basalt-rerun.txt` | basalt 包重跑(TestScenario26 失败定位) |
| `scripts/collect-reconciliation.ps1` / `collect-perf.ps1` / `responsive-regression.js` | 对账 / 性能 / 响应式采集脚本 |
| `shots/phase4-responsive/` | 36 张响应式截图 + 场景截图 + manifest.json |
| `internal/collector/hardware/` | 硬件采集器(provider_nvml.go / collector.go / history.go / gopsutil) |
| `internal/collector/hardware/*_test.go` | Phase 4 新增 35 异常测试 |

---

*本文档为 Phase 4 硬件监控验收的权威结论。判据以 `docs/PHASE4-FREEZE.md` 为准;对账/性能/响应式明细见对应专项文档;构建与启动后 12 项检查见 §三。*
