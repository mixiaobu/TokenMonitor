# Phase 4 Freeze — Windows 原生硬件采集契约(v1.0,2026-12-29)

> 负责人(lead)冻结。所有子代理以本文档为准;与任务书冲突处以任务书为准,与本文档其余冲突处以本节为准。
> 任务书:Phase 4「Windows 原生硬件监控」。目标:完成 Phase 4,结束后停止,不进入下一阶段。

## 0. 实机事实(2026-12-29 实测,非假设)
- **GPU 0**:Tesla V100-PCIE-32GB,UUID `GPU-8b915619-cb2f-3b67-f1c1-92c821edb38f`,PCI `00000000:3B:00.0`,TCC(风扇 `[N/A]`),power 45.18W,mem 32768/32085/542 MiB,temp 37°C,clocks 1380/877,P0。
- **GPU 1**:NVIDIA T400 4GB,UUID `GPU-1fd3ffac-7a17-3d47-1e62-f98b9298b769`,PCI `00000000:AF:00.0`,WDDM(风扇 38%,**power `[N/A]`**),mem 4096/2499/1445,temp 43°C,clocks 675/5000,P0。
- **CPU**:2× Intel Xeon Platinum 8168 @ 2.70GHz = **2 物理处理器 / 48 物理核 / 96 逻辑线程**(>64 逻辑线程 → **processor groups** 必须正确)。
- **内存**:物理 274,518,802,432 B(255.66 GiB ≈ 256GB);pagefile 262144 MB。
- **驱动** 582.99;**OS** Windows 11 专业工作站版 build 26200;go1.27.5;`nvidia-smi` 可用。
- 两卡各有缺失传感器(V100 无风扇、T400 无功率)→ 逐指标 null 是真实场景,必须覆盖。

## 1. 现状(Phase 3.5 末尾,Phase 4 的起点)
- 硬件数据源:demo 模式 = `internal/collector/mock`(假硬件,2 卡 V100/T400);**real 模式 = Basalt 引擎 `/metrics` 的 `hardware`+`hardware_static` 节**(`basalt/mapping.go:mapSystemStatus`),非本地采集。
- 采集器接口 `collector.Collector`(`internal/collector/collector.go:50/56`):`SystemStatus() *model.SystemStatus`、`SystemHistory(metric string, window time.Duration, gpu int) []model.HistPoint`。
- Hub `CollectorHub` 缓存 `Snapshot{Engine,Requests,System,Today,Live,Throughput}`;`Start` 只 tick token 采集器;`SystemStatus()/SystemHistory()` 委托 `col()`。
- SSE(`internal/server/sse.go`):事件名 `engine|requests|throughput|system` + `hello` + `snapshot`;同类事件 250ms 节流;snapshot 含 system。
- API:`GET /api/v1/system` → `{demo_mode, system}`;`GET /api/v1/system/history?metric=gpu_util|gpu_mem|cpu|mem&window=5m|15m|1h&gpu=0|1`(**gpu 参数硬编码 0|1**,`handlers.go:933`)→ `{demo_mode, metric, window, gpu, points:[{ts,value}]}`。
- 配置 `collection.hardware_interval_ms` 默认 2000(`config.go:33`),`validateInterval` 已存在,`CollectionIntervals()` 读(engineMS,hwMS)。**硬件不写 SQLite**(仅内存环 + SSE/REST)。
- `internal/collector/hardware/` 目前只有 README.md(设计预留:输出 model.SystemStatus、进 "system" 事件 + SystemHistory 环、端点不变、单二进制无 CGO)。

## 2. 架构决策(冻结)
- **D1 依赖**:新增 `github.com/shirou/gopsutil/v4`(已 `go get`,v4.26.11,纯 Go 无 CGO)用于 CPU/内存/静态信息。NVML 用 **stdlib `syscall.NewLazyDLL` 手写绑定**(无 CGO、运行时加载、无构建期依赖)。**禁止**引入 cgo / CUDA toolkit / Python / 环境变量 / 管理员权限 / 分发 DLL / 常驻进程。`golang.org/x/sys` 升到 v0.50.0(随 gopsutil)。
- **D2 本地硬件采集器为 real 模式唯一硬件源**:`internal/collector/hardware.HardwareCollector` 独立 goroutine 采集 GPU/CPU/内存,**不依赖 Basalt**。Basalt `/metrics` 的 hardware 映射(`mapSystemStatus`)**保留但对账用**,不再喂 SystemStatus。NVML 整体不可用 → GPU 列表空 + `status.nvml_available=false`,CPU/内存/Token/Basalt 照常(任务书 §8)。
- **D3 demo/real 严格分离**:demo → mock 采集器假硬件(`SystemStatus.Status=nil`);real → 硬件采集器真数据(`Status` 非 nil)。**模拟值不得混入真实模式**,反之亦然。
- **D4 设备身份**:历史按 **UUID** 主键(PCI 次键);显示 index = 当前枚举顺序。index→UUID 映射在枚举/重检测时重建;GPU 消失则曲线停止(旧点 1h 后自然过期),**不串行、不挪用**。
- **D5 单位**:内部采样一律 `int64` 字节 / `float64`;API 显存 MB(`float64`,÷1048576)、功率 W(mW÷1000)、时钟 MHz、温度 °C、利用率/占比 0–100。`used = total − available`(内存与显存同口径)。`model.MemStatus` 保持 `*_mb`(float64 对 ≤2^53 字节→MB 无损);前端 GiB/MiB 由 MB 换算。
- **D6 null 规则**:传感器缺失/错误 → **null,绝不补 0**。CPU 利用率首采样(无前值)→ null。TCC 风扇 → null;T400 功率 → null。NVML 不可用 → GPU 字段 null + 设备/全局错误态。前端 null → "—" + 原因。
- **D7 故障隔离**:单 GPU `Sample` 失败 → 该卡动态字段 null + `GPUStatus.Error` 置位,其余卡正常;单 GPU `StaticInfo` 失败 → 保留条目(index/uuid 可能 null)+ Error;`Init` 失败 → 无 GPU + `status.nvml_available=false`。CPU/内存任一失败 → 对应 `status.cpu_ok/mem_ok=false`,另一照常。
- **D8 间隔热更新**:硬件采集器每 tick 读 `CollectionIntervals()`;间隔变更(500/1000/2000/3000/5000/10000/自定义)→ 下一 tick 生效,**不重建 goroutine、不清空曲线、不丢历史**。
- **D9 历史环**:有界 **1 小时**,每 (设备UUID, metric) 一序列 + (cpu) + (mem)。2s 间隔 → 1800 点/序列。查询降采样 **≤600 点/窗口**(保留峰值)。内存预算 < 5MB。metric 集合冻结为:`gpu_util`(%)、`gpu_mem`(显存**容量占比** % = used/total×100)、`gpu_temp`(°C)、`cpu`(%)、`mem`(内存容量占比 %)。
- **D10 SSE**:`system` 事件携 `SystemStatus`(real 模式来自硬件采集器),每 `hardware_interval` 一条;**只推当前快照,不推全量历史**(断线重连前端经 REST 补)。`hello` 含 `hardware_interval_ms`。snapshot 的 `system` 实时 overlay `hub.SystemStatus()`(同 today overlay 修复模式,避免 SetCollector 后陈旧)。real 模式下 hub **过滤 Basalt 的 `system` 事件**(防双发)。
- **D11 重新检测**:`POST /api/v1/system/reinit` → 重新枚举 GPU(NVML Shutdown+Init、重读静态身份),**保留历史环**。仅 real 模式有效(demo 返回 ok + 现有 status)。
- **D12 引擎离线独立性**:硬件摘要更新**不得**依赖 Basalt 在线(Basalt 停机/离线时 GPU/CPU/内存/吞吐摘要仍刷新)。
- **D13 不做**:GPU/CPU 调优控制(只读)、能耗/电费、进程/磁盘/网络管理、正式循环调外部进程(对账脚本除外)、硬编码硬件型号/数量、把模拟数据混入真实模式。

## 3. 冻结接口(子代理严格按此签名编码;lead 合并时审查)

> **接口/类型声明已冻结在 `internal/collector/hardware/types.go`(lead 所有,勿改)**:GPUProvider/DeviceInfo/GPUSample/SysProvider/CPUStatic/HardwareSource/哨兵错误/`Metric*` 常量都在那里。各代理在**自己的文件**里实现这些接口,**不要重复声明**。下方代码块为契约快照(以 types.go 为准)。

### 3.1 GPU Provider(Agent A 实现真 NVML;`internal/collector/hardware/provider.go`)
```go
package hardware
// DeviceInfo:GPU 静态身份(枚举时缓存,变化时才更新)。
type DeviceInfo struct {
    Index         int
    Name          *string
    UUID          *string // 主身份键
    PCIBusID      *string
    DriverVersion *string
    DriverMode    *string // "TCC"|"WDDM"|nil
}
// GPUSample:某时刻单卡动态指标。nil 字段 = 传感器缺失或错误(绝不补 0)。
type GPUSample struct {
    UtilPct      *float64 // 0-100
    MemUtilPct   *float64 // 显存带宽活动利用率 0-100(NVML utilization.memory)
    MemTotalB    *int64
    MemUsedB     *int64
    MemFreeB     *int64
    TempC        *float64
    CoreClockMHZ *float64
    MemClockMHZ  *float64
    FanPct       *float64 // TCC → nil
    PowerW       *float64 // 无传感器(T400)→ nil
    PerfState    *string  // "P0".."P12"|nil
}
// GPUProvider:GPU 指标源。真实现运行时加载 nvml.dll;MockProvider 注入失败供测试。
type GPUProvider interface {
    Init() error                // nvmlInit;访问被拒 → ErrNoPermission
    Shutdown() error            // nvmlShutdown(幂等)
    DeviceCount() (int, error)  // 可见 GPU 数
    StaticInfo(idx int) (DeviceInfo, error) // 身份+静态(缓存)
    Sample(idx int) (GPUSample, error)      // 动态指标;error = 该卡故障(隔离)
}
```
- 哨兵错误:`ErrNoPermission`、`ErrNotSupported`(传感器缺失)、`ErrUninitialized`、`ErrUnknownDevice`。`nvmlErrorString` 映射。
- NVML 绑定(`nvml/` 子包,`syscall.NewLazyDLL`):`nvmlInit_v2/nvmlShutdown/nvmlErrorString/nvmlDeviceGetCount_v2/nvmlDeviceGetHandleByIndex_v2/nvmlDeviceGetUUID/nvmlDeviceGetPciInfo_v3/nvmlSystemGetDriverVersion/nvmlDeviceGetDriverModel_v2/nvmlDeviceGetUtilizationRates/nvmlDeviceGetMemoryInfo/nvmlDeviceGetTemperature/nvmlDeviceGetClockInfo_v2/nvmlDeviceGetFanSpeed/nvmlDeviceGetPowerUsage/nvmlDeviceGetPerformanceState`。DLL 搜索:`%SystemRoot%\System32\nvml.dll` → `C:\Program Files\NVIDIA Corporation\NVSMI` → 驱动目录;全部失败 → `ErrNoPermission`/不可用态(不 panic)。**LazyDLL 加载失败不得崩进程**。
- `MockProvider`(导出,供 F 测试):可注入 计数/身份/采样 的任意失败、缺失传感器、GPU 消失/重现、Init 拒绝。

### 3.2 系统 Provider(Agent B 实现 gopsutil;`internal/collector/hardware/sysprovider.go`)
```go
// CPUStatic:CPU 静态身份。
type CPUStatic struct {
    Name    *string
    Sockets *int // 物理处理器数(本机 = 2)
    Cores   *int // 物理核总数(48)
    Threads *int // 逻辑线程总数(96)
}
// SysProvider:CPU/内存源。CPUPercent 有状态(内部持前值),首采样返回 nil。
type SysProvider interface {
    CPUInfo() (CPUStatic, error)
    CPUPercent() (*float64, error) // 0-100;首次/无前值 → nil;内部用 gopsutil cpu.Times 增量自算(勿用包级全局)
    MemInfo() (totalB, usedB, availB *int64, err error) // 字节;used=total-avail;GlobalMemoryStatusEx 口径(>128GB 正确)
    SwapInfo() (totalB, usedB *int64, err error)         // pagefile/swap
}
```
- **processor groups**:96 线程 >64 → 必须用 group-aware 源(gopsutil `cpu.Info()`/`cpu.Times` 经 `GetLogicalProcessorInformationEx`/`GetSystemTimes` 跨组聚合;验证 Threads=96、Cores=48、Sockets=2)。`cpu_other.go`/`memory_other.go` 提供非 Windows 桩(返回 not-supported,null)。

### 3.3 硬件采集器(Agent C;`internal/collector/hardware/collector.go`、`history.go`、`static.go`)
```go
type HardwareCollector struct{ /* gpu GPUProvider; sys SysProvider; intervals func()(int,int); emit func(collector.Event); ring; status */ }
func NewHardwareCollector(gpu GPUProvider, sys SysProvider, intervals func() (engineMS, hwMS int), emit func(collector.Event)) *HardwareCollector
func (h *HardwareCollector) Start(ctx context.Context)             // 独立 goroutine;每 hwMS 采样
func (h *HardwareCollector) SystemStatus() *model.SystemStatus     // 最新快照(含 Status);无样本时 CPU/Mem null、GPUs 可能空
func (h *HardwareCollector) SystemHistory(metric string, window time.Duration, gpuIdx int) []model.HistPoint
func (h *HardwareCollector) Reinit() error                          // 重枚举 GPU,保留环
func (h *HardwareCollector) Stop()
func (h *HardwareCollector) Tick(now time.Time)                     // 单次采样(测试/复用);内部加环 + 更新 status
```
- Hub 集成(Agent C,`internal/collector/collector.go`):加 `hardware HardwareSource` 字段 + `SetHardwareProvider(hw HardwareSource)`;`HardwareSource` 接口 = `{SystemStatus() *model.SystemStatus; SystemHistory(metric string, window time.Duration, gpuIdx int) []model.HistPoint}`。`hub.SystemStatus()/SystemHistory()` 在 hardware 源非 nil 时优先委托它;real 模式 app 设置它,demo 模式留 nil(走 mock 采集器)。加 `hub.PublishEvent(ev collector.Event)` 转发外部事件到 listeners(硬件采集器 emit 用它)+ 更新 snapshot.System。snapshot 的 system 实时 overlay。
- app 接线(Agent C,`internal/app/app.go`):real 模式创建 `HardwareCollector`(真 NVML provider + gopsutil provider),`hub.SetHardwareProvider(hw)` + `hw.Start(ctx)` + emit→`hub.PublishEvent`;demo 模式不创建(mock 供硬件)。`ReloadCollector`/demo↔real 切换时正确起停硬件采集器(不泄漏 goroutine)。
- API(Agent C,`internal/api/handlers.go`/`dto.go`):`system` 不变 shape(SystemStatus 已扩展);`systemHistory` metric 加 `gpu_temp`、gpu 参数按当前枚举数校验(0..N-1,不再硬编码 0|1;cpu/mem 忽略 gpu);新增 `POST /api/v1/system/reinit`(路由注册同处)→ `{demo_mode, ok, status}`。

## 4. API/SSE 契约(冻结,前端 Agent D 据此)
- `GET /api/v1/system` → `{demo_mode:boolean, system:SystemStatus}`。`SystemStatus` 新增:`gpus[].uuid/pci_bus_id/driver_version/driver_mode/mem_free_mb/mem_percent/mem_util/perf_state/error`、`cpu.sockets`、`status?:HardwareStatusInfo{nvml_available,cpu_ok,mem_ok,last_error,interval_ms,started_at,last_sample_at,samples}`。
- `GET /api/v1/system/history?metric=gpu_util|gpu_mem|gpu_temp|cpu|mem&window=5m|15m|1h&gpu=<idx>` → `{demo_mode, metric, window, gpu, points:[{ts:number, value:number|null}]}`。**value null = 断档**(前端画间隙,不补 0、不桥接)。gpu 为当前枚举 index;cpu/mem 忽略 gpu。
- `POST /api/v1/system/reinit` → `{demo_mode, ok:boolean, status:HardwareStatusInfo|null}`。
- SSE `system` 事件 data = `SystemStatus`(同 REST)。`snapshot` 含 system。`hello` 含 `hardware_interval_ms`。
- TS 类型(`frontend/src/api/types.ts`)同步扩展 `GPUStatus/CPUStatus/SystemStatus/HardwareStatusInfo`( additive,可空)。`client.ts` 加 `reinitSystem()`;`getSystemHistory` metric 联合加 `'gpu_temp'`、gpu 参数放宽为 number。

## 5. 文件所有权(严格,禁止越界;跨文件需求报 lead)
- **Lead**:internal/model/types.go(已扩展)、go.mod(已加 gopsutil)、**internal/collector/hardware/types.go(冻结共享接口/类型/错误/常量,勿改)**、docs/PHASE4-FREEZE.md、docs/PHASE4-ACCEPTANCE.md(终稿)、合并冲突仲裁。
- **Agent A**:internal/collector/hardware/nvml/**、provider_nvml.go(真 NVML GPUProvider 实现)、provider_mock.go(MockProvider)、provider_test.go。**实现** types.go 的 GPUProvider,勿重复声明接口。
- **Agent B**:internal/collector/hardware/sysprovider.go(gopsutil SysProvider 实现)、cpu_windows.go、memory_windows.go、cpu_other.go、memory_other.go、sysprovider_test.go。**实现** types.go 的 SysProvider。
- **Agent C**:internal/collector/hardware/collector.go、history.go、static.go;internal/collector/collector.go(hub);internal/app/app.go;internal/api/handlers.go、dto.go、routes(若独立)。
- **Agent D**:frontend/src/**(SystemView.vue、views/system/*、views/OverviewView.vue、views/overview/HardwareSummary.vue、api/client.ts、api/types.ts、api/sse.ts、stores/*)。
- **Agent E**:internal/collector/basalt/**(adaptive_secs→channelb.go、last_delta_requests→channela.go)、internal/storage/**(cache_hit_rate 根因+修复)、docs/PHASE3.5-FOLLOWUP.md。**不改** handlers.go/model/types.go(需求报 lead)。
- **Agent F**:internal/collector/hardware/*_test.go(异常场景)、docs/PHASE4-HW-RECONCILIATION.md、docs/PHASE4-PERF.md、响应式布局回归脚本。**第二波**(A/B/C 落地后);先写对账/布局/性能脚手架。

## 6. 验收映射(任务书 §16–21 → 代理)
- §16 real/demo 分离 → A/B/C/D + F(异常测试)。
- §17 性能 → F(进程 CPU/WebView2/WS/堆/goroutine/句柄/单次耗时/tick 偏差/SSE 体积;1/3/5 客户端 × 500/2000/5000ms)。
- §18 独立对账 → F(nvidia-smi CSV 逐卡逐指标;PowerShell CPU/内存;差异原因+阈值+可接受/不可接受)。
- §19 35 项异常 → F(mock provider:NVML 不可用/拒绝/单卡失败/消失重现/传感器缺失/温度异常/CPU 无权限/内存>128GB/processor groups/间隔热更/重检测保历史/断线重连/引擎离线/多客户端/多卡身份/降采样/边界)。
- §20 响应式 → D 实现 + F 回归(9 档 × 概览/系统 × 亮/暗 + 场景:超长名称/2 或 4 卡/无卡/256GB/不支持传感器/全可用/图表断档/手机横屏/时间切换)。
- §21 最终 → Lead(wails build、EXE 替换校验、启动后验证、14 交付、A–L)。
- Phase 3.5 收尾 → E(adaptive_secs、last_delta_requests、cache_hit_rate 根因、--totals-file 只读核对)。

## 7. 构建/工具链
- Go:`C:\Users\mixiaobu\sdk\go1275\go\bin`(go1.27.5);模块 `tokenmonitor`,go 1.27.5。
- 构建:`wails build`(BOM 安全:JSON/源文件无 BOM);`go build ./...`、`go vet ./...`、`go test ./internal/... -count=1`、`-race`(collector/hardware)。
- 前端:`cd frontend; pnpm install; pnpm type-check; pnpm build`(vite→build/bin/frontend)。
- 运行:app 监听 9191;`build\bin\TokenMonitor.exe`(替换前核对路径+mtime+大小,优雅关闭再替换);数据目录 `TokenMonitor\data`(demo=mock.db,real=monitor.db)。
- 引擎:Basalt 127.0.0.1:9091(Qwen4-35B-A3B UD-Q8_K_XL-DQ8,V100-32GB,3 slots)。real 模式连它;demo 模式 mock。