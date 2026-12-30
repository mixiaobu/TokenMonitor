# Phase 4 硬件对账报告(FREEZE §18)

- **采集者**:Agent F(验收)
- **日期**:2026-12-29
- **应用**:real 模式,`build\bin\TokenMonitor.exe`,REST `http://127.0.0.1:9191/api/v1/system`(HTTP 200)
- **对照源**:
  - `nvidia-smi --query-gpu=index,name,uuid,pci.bus_id,driver_version,driver_model.current,utilization.gpu,utilization.memory,memory.total,memory.used,memory.free,temperature.gpu,clocks.current.sm,clocks.current.memory,fan.speed,power.draw,pstate --format=csv`(驱动 582.99;`driver_mode` 字段在 582.99 上报错,改用 `driver_model.current`)
  - PowerShell:GlobalMemoryStatusEx(经 `Microsoft.VisualBasic`/P-Invoke 口径)、`Get-CimInstance Win32_ComputerSystem / Win32_Processor / Win32_OperatingSystem`、`Get-Counter '\Processor(_Total)\% Processor Time'`
- **原始证据**:`docs/evidence/nvidia-smi-{1,2,3}.csv`(06:52:22 / 06:52:24 / 06:52:27)、`docs/evidence/powershell-system.json`(06:52:27)、`docs/evidence/app-rest.json`(06:52:37)。采集脚本 `scripts/collect-reconciliation.ps1`。
- **采样时刻差**:nvidia-smi 与 PowerShell 在 06:52:22–27,应用快照在 **06:52:37**(晚 10–15 秒)。所有"瞬时值"字段的对比都必须考虑这个窗口差。
- **判定阈值**(逐字段列出):
  - **恒等字段**(uuid/pci/驱动/名称/路数/核数/线程数/显存总量/内存总量):**必须逐字节一致**,否则不可接受。
  - **瞬时值字段**(利用率/功率/温度/频率/显存已用/内存已用/可用):**允许采样窗口差 + 负载波动**,判据 = 差值能被 10–15s 窗口差与该指标的已知波动幅度解释,且应用侧内部自洽(used+free=total 等)。
  - **传感器缺失字段**:预期 `null`(绝不补 0),与 CLI `[N/A]` 对应即通过。

---

## 1. GPU 0 — Tesla V100-PCIE-32GB(TCC)

| 字段 | nvidia-smi(06:52:22/24/27) | 应用(06:52:37) | 差异 / 原因 | 判定 |
|---|---|---|---|---|
| index / name | 0 / Tesla V100-PCIE-32GB | 0 / Tesla V100-PCIE-32GB | 一致 | ✅ 可接受(恒等) |
| uuid | GPU-8b915619-cb2f-3b67-f1c1-92c821edb38f | 同左 | 逐字节一致 | ✅ 可接受(恒等) |
| pci.bus_id | 00000000:3B:00.0 | 00000000:3B:00.0 | 一致 | ✅ 可接受(恒等) |
| driver_version | 582.99 | 582.99 | 一致 | ✅ 可接受(恒等) |
| driver_mode | TCC(driver_model.current) | TCC | 一致 | ✅ 可接受(恒等) |
| utilization.gpu | 99 / 99 / 99 % | 99 % | 一致(满载) | ✅ 可接受 |
| utilization.memory | 42 / 43 / 42 % | 41 % | −1~2pp;瞬时值,10–15s 窗口差 | ✅ 可接受 |
| memory.total | 32768 MiB | 32768 MiB | 一致 | ✅ 可接受(恒等) |
| memory.used | 32147 MiB(3 次相同) | 32288.6 MiB | +141.6 MiB(+0.44%)。注意 CLI 自身 used+free=32147+480=32627 ≠ 32768(**141 MiB CLI 记账缺口**);应用 32288.6+479.4=**32768.0 精确自洽** → 差异主体是 CLI 记账口径,余量为 15s 漂移 | ✅ 可接受(见 §4 怪癖 2) |
| memory.free | 480 MiB | 479.4 MiB | −0.6 MiB | ✅ 可接受 |
| memory_percent(应用侧) | —(CLI 无此字段) | 98.53687286376953 % | = 32288.6…/32768×100,按**原始字节**计算(MB 字段是舍入显示值),自洽 | ✅ 可接受 |
| temperature.gpu | 61 / 61 / 61 °C | 61 °C | 一致 | ✅ 可接受 |
| clocks.current.sm | 1380 / 1380 / 1380 MHz | **0 MHz** | ⚠️ NVML 已知瞬态怪癖(见 §4 怪癖 1):`provider_nvml.go:208-213` 注释已记录;perf.json 基线 10 次采样中 2 次读 0(07:02:51、07:03:01),同期其余读 1380;07:02 的 S3 截图亦显示 1380。**直通 NVML 原值,非采集/历史 bug** | ✅ 可接受(已知怪癖,非回归) |
| clocks.current.memory | 877 MHz | 877 MHz | 一致 | ✅ 可接受 |
| fan.speed | [N/A] ×3 | **null** | TCC 模式无风扇传感器;冻结契约要求 null 绝不补 0 ✓ | ✅ 可接受(预期缺失) |
| power.draw | 157.88 / 156.33 / 160.81 W | 171.72 W | +7~10%。V100 99% 负载下功率秒级波动极大:perf.json 基线 20s 内 135.8–167.4 W(±10%+);15s 窗口差 + 波动可解释 | ✅ 可接受 |
| pstate | P0 ×3 | P0 | 一致 | ✅ 可接受(恒等) |

## 2. GPU 1 — NVIDIA T400 4GB(WDDM)

| 字段 | nvidia-smi(06:52:22/24/27) | 应用(06:52:37) | 差异 / 原因 | 判定 |
|---|---|---|---|---|
| index / name | 1 / NVIDIA T400 4GB | 同左 | 一致 | ✅ 可接受(恒等) |
| uuid | GPU-1fd3ffac-7a17-3d47-1e62-f98b9298b769 | 同左 | 逐字节一致 | ✅ 可接受(恒等) |
| pci.bus_id | 00000000:AF:00.0 | 同左 | 一致 | ✅ 可接受(恒等) |
| driver_version / mode | 582.99 / WDDM | 582.99 / WDDM | 一致 | ✅ 可接受(恒等) |
| utilization.gpu | 1 / 1 / 1 % | 2 % | +1pp;近空闲 GPU 的量化噪声,10–15s 窗口差 | ✅ 可接受 |
| utilization.memory | 1 % | 1 % | 一致 | ✅ 可接受 |
| memory.total | 4096 MiB | 4096 MiB | 一致 | ✅ 可接受(恒等) |
| memory.used | 2301 MiB(3 次相同) | 2453.8 MiB | +152.8 MiB(+6.6%,但仅占总量 3.7%)。CLI used+free=2301+1643=3944 ≠ 4096(**152 MiB CLI 记账缺口**,数值上恰与差值相同 → 主体是 CLI 口径);应用 2453.8+1642.2=**4096.0 精确自洽**。T400 挂着 WDDM 桌面(24 个 WebView2 进程),近空闲下缓慢爬升 | ✅ 可接受(见 §4 怪癖 2) |
| memory.free | 1643 MiB | 1642.2 MiB | −0.8 MiB | ✅ 可接受 |
| memory_percent | — | 59.90772247314453 % | = 原始字节口径(2453.8 是舍入显示值),自洽 | ✅ 可接受 |
| temperature.gpu | 39 °C ×3 | 39 °C | 一致 | ✅ 可接受 |
| clocks.current.sm / .memory | 300 / 405 MHz(3 次相同) | 300 / 405 MHz | P8 空闲频率稳定,一致 | ✅ 可接受 |
| fan.speed | 38 % | 38 % | 一致(WDDM 卡有风扇传感器) | ✅ 可接受 |
| power.draw | [N/A] ×3 | **null** | T400 无功率传感器(NVML 返回 unsupported);冻结契约要求 null 绝不补 0 ✓ | ✅ 可接受(预期缺失) |
| pstate | P8 ×3 | P8 | 一致 | ✅ 可接受(恒等) |

## 3. CPU 与内存(PowerShell vs 应用)

| 字段 | PowerShell(06:52:27) | 应用(06:52:37) | 差异 / 原因 | 判定 |
|---|---|---|---|---|
| CPU 名称 | Intel(R) Xeon(R) Platinum 8168 CPU @ 2.70GHz(Win32_Processor) | 同左 | 逐字节一致 | ✅ 可接受(恒等) |
| 路数 sockets | 2(Win32_ComputerSystem ×2,Supermicro X11DPi-N(T),各 1 路) | 2 | 一致 | ✅ 可接受(恒等) |
| 核数 cores | 2 × 24 = 48(Win32_Processor NumberOfCores) | 48 | 一致 | ✅ 可接受(恒等) |
| 线程数 threads | 2 × 48 = 96(NumberOfLogicalProcessors;>64 逻辑线程 → Windows processor groups) | **96** | 一致:gopsutil 正确聚组,**无 64 线程截断** | ✅ 可接受(恒等) |
| CPU 利用率 | Get-Counter % Processor Time:56.34(首采样)/ 55.84(2s 差分) | 53.9894265961773 % | −1.85~2.35pp。96 线程繁忙机器上 CPU% 秒级变动;gopsutil 用上一次 tick(2s)差分 vs Get-Counter 1s/2s 窗口,且相差 10s → 窗口差可解释 | ✅ 可接受 |
| 内存总量 | GMSX total_phys = 274 518 802 432 B = 261 801.53125 MiB(≈255.66 GiB) | total_mb = 261801.5 | 精确一致(0.1 MiB 舍入)。**>128 GiB 口径正确:GlobalMemoryStatusEx 64 位路径,无 32 位/4 GiB 截断** | ✅ 可接受(恒等) |
| 内存已用 | 由 total−avail 推得 @06:52:27:221 737.6 MiB | used_mb = 221782.5(= 261801.5 − 40019,**精确自洽**) | +44.9 MiB / 10s(可用内存反向漂移同量) | ✅ 可接受 |
| 内存可用 | GMSX avail = 42 009 845 760 B = 40 063.6 MiB @06:52:27 | available_mb = 40019 @06:52:37 | −44.6 MiB / 10s,方向与 used 漂移一致 | ✅ 可接受 |
| 内存占用率 | GMSX dwMemoryLoad = 84(整数近似) | 84.71398867391078 % = 221782.5/261801.5×100 | 应用按字节精确计算,GMSX 为整数口径,一致 | ✅ 可接受 |
| 系统版本(参考) | Win11 专业工作站版 10.0.26200;pagefile 262144 MB | —(非应用字段) | 背景信息 | — |

> 注:GPU 的**进程级**显存占用(Python 进程各占多少)无法用 `Get-Counter` 对照——本机未暴露 GPU 进程内存计数器(powershell-system.json 已记录),此项**未测**。

## 4. 已知怪癖(非回归,记录在案)

1. **V100 core_clock 瞬态读 0**:驱动 582.99 + TCC 下,NVML `clocks.current.sm` 在持续负载时偶发返回 0(本次对账 1/1 应用快照、perf 基线 2/10、代码注释 `provider_nvml.go:208-213` 记录约 3/8)。采集器**直通 NVML 原值**,不伪造不吞并 → 前端显示 0 MHz。若产品层想消除,可考虑 provider 层"读 0 重试一次"或"0 → null"(属产品决策,冻结契约未要求,Agent F 未改代码)。
2. **nvidia-smi CLI 的 used+free ≠ total**:V100 缺 141 MiB、T400 缺 152 MiB(驱动保留区记账口径,CLI 显示问题)。应用经 NVML `MemoryInfo` 取数,**used+free=total 精确成立**(32288.6+479.4=32768.0;2453.8+1642.2=4096.0)→ 应用侧比 CLI 对照更自洽。
3. **TCC 风扇 = null、T400 功率 = null**:冻结契约预期的传感器缺失,**绝不补 0** ✓(前端显示"—"+注记"S TCC 模式无风扇传感器",见 S3 截图)。

## 5. status / history 对账

| 项 | 期望 | 实际(app-rest.json @06:52:37) | 判定 |
|---|---|---|---|
| status.nvml_available | true(nvidia-smi 正常) | true | ✅ |
| status.cpu_ok / mem_ok | true | true / true | ✅ |
| status.last_error | null | null | ✅ |
| status.interval_ms | 2000(默认设置) | 2000 | ✅ |
| status.samples / started_at | 单调递增,≈(06:52:37−06:20:08)/2s ≈ 978 | 974 / 1798496408682(≈06:20:08 启动) | ✅ |
| history 15m 点数 | 900s ÷ 2s = 450,≤600(§D9 降采样上限) | 5 个 metric 各 **450** 点,null_count 0 | ✅ |
| history 时间跨度 | 无断档 | first_ts 1798497457975 → last_ts 1798498355975(898 000 ms / 450 点 ≈ 1995.6 ms/点) | ✅ |
| history 末点 == status 当前值 | 环与快照一致 | gpu_util 99=99;gpu_mem 98.53687286376953=mem_percent;cpu 53.9894265961773=percent;mem 84.71398867391078=percent;gpu_temp 61=61 | ✅ 全部精确一致 |

## 6. 结论

- **恒等字段全部逐字节一致**(uuid/PCI/驱动/名称/TCC-WDDM/P-state/路数/核数/线程数/显存总量/内存总量),processor groups 正确聚合为 2/48/96,**>128 GiB 内存口径正确**。
- **瞬时值字段全部可接受**:差异均被 10–15s 采样窗口差 + 指标已知波动幅度解释,且应用侧内部自洽(显存 used+free=total 精确、内存 used+avail=total 精确、history 末点==status)。
- **传感器缺失符合预期**:TCC 风扇 null、T400 功率 null,未补 0。
- **无不可接受项**。两个记录在案的怪癖(V100 core_clock 瞬态 0;CLI used+free≠total)均非采集器回归,见 §4。