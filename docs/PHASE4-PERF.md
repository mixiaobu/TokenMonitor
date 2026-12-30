# Phase 4 性能报告(FREEZE §17)

- **采集者**:Agent F(验收)
- **日期**:2026-12-29,测量窗口 **07:02:45 – 07:05:39**(real 模式,`build\bin\TokenMonitor.exe`,REST/SSE `127.0.0.1:9191`)
- **方法**:脚本 `scripts/collect-perf.ps1`(pwsh,`Get-Process`/`Get-Counter` + `curl.exe -sN` SSE 捕获 + REST 轮询),原始数据 `docs/evidence/perf.json`、`docs/evidence/sse-1client.txt`。
- **诚实声明**:仓库**没有 pprof/debug 端点**(grep 全仓 `*.go` 无 `net/http/pprof`、无 `/debug/pprof` 路由)→ **Go 堆字节数与 goroutine 数无法外部测量**,下文以进程工作集(WD/PM)+ 结构性论证替代,并建议 lead 加 pprof(见 §6)。标注"估算/未测"处即未测。

## 1. 进程资源(基线 A,无 SSE 客户端,间隔 2000ms,07:02:45–07:03:05,20.4s 窗口)

| 指标 | 起点 | 终点 | 备注 |
|---|---|---|---|
| TokenMonitor CPU | 90.406 CPU-s | 91.141 CPU-s | **3.59% / 单核**((91.141−90.406)/20.4×100);空闲采集态,含 2 秒 tick 的 NVML+gopsutil 采样 |
| TokenMonitor 工作集 WS | 132.8 MB | 132.8 MB | 20s 内零增长 |
| TokenMonitor PM | 145.8 MB | 145.8 MB | 稳定 |
| TokenMonitor 句柄 | 727 | 728 | +1 / 20s,无句柄泄漏信号 |
| TokenMonitor 线程 | 34 | 34 | 稳定(采集 goroutine 为 M: N 调度,非 OS 线程) |
| WebView2(24 进程合计) | WS 818.9 MB / PM 883.2 MB / 句柄 13998 / 线程 887 | WS 821.2 MB / PM 886.1 MB / 句柄 14004 / 线程 887 | 前端宿主;20s +2.3 MB WS(图表渲染缓存),非 Go 侧 |

> Go 堆 / goroutine 数:**未测**(无 pprof 端点)。WS 132.8 MB 为整进程口径(含 Go runtime、token 历史环、DB 缓存等),不能单独归因硬件历史环。

## 2. tick 节拍与漂移(冻结 §17:tick 不漂移)

| 场景 | 设定间隔 | 实测(历史环相邻点差分) | 偏差 | CPU(单核%) |
|---|---|---|---|---|
| 基线 A | 2000 ms | n=8:avg **2000** ms,min 1999,max 2001 | **≤ ±1 ms(0.05%),14s 内无累积漂移** | 3.59 |
| C-1 | 500 ms | n=8:avg **500**,min=max=500 | 0 ms | 4.89 |
| C-2 | 5000 ms | n=8:avg **5000**,min=max=5000 | 0 ms | 1.56 |
| C-3(恢复) | 2000 ms | n=8:avg **2000.1**,min 1999,max 2001 | ≤ ±1 ms | 3.70 |

- **间隔热更新生效性**:PUT 设置后**下一个 tick 即按新间隔出点**(500/5000/2000 三档差分精确跟踪),且 samples 计数单调 1336→1361→1370、历史环点数持续增长 → **不重建 goroutine、不清空历史**(与单测 `TestIntervalHotUpdate*` 一致)。
- CPU 随间隔频率伸缩(5000ms→1.56%,500ms→4.89%),符合"采样成本 ∝ 频率"预期。

## 3. SSE 事件体积与多客户端扇出(冻结 §17:1/3/5 客户端)

**单客户端 10s 捕获**(curl -sN,07:02:5x,`docs/evidence/sse-1client.txt` + perf.json `baseline.sse_10s`):

| 事件类型 | 条数 | 总字节 | 均值 | 说明 |
|---|---|---|---|---|
| snapshot | 1 | **266 951 B** | 260.7 KB | **仅连接时一次**的全量快照(含 token/请求历史)——见下方注 |
| system | 5 | 6 316 B | **1 263.2 B**(min 1260 / max 1264) | 2 GPU+CPU+内存,体积稳定;2s 间隔 → **≈632 B/s/客户端** |
| requests | 10 | 15 887 B | 1 588.7 B | 引擎侧事件 |
| throughput | 10 | 875 B | 87.5 B | |
| engine | 2 | 866 B | 433 B | |
| hello | 1 | 120 B | 120 B | |
| 合计(10s) | 29 | **291 073 B** | | 其中 91.7% 是一次性 snapshot |

> **注(snapshot 体积)**:每建立一条 SSE 连接推送一次 ~260 KB 全量快照。5 客户端同时连接 = ~1.3 MB 一次性突发(局域网/回环可忽略;若未来快照继续增大,可考虑按需拉取替代——**产品决策,未改代码**)。

**客户端扇出**(每档 10s 窗口,数各客户端收到的 system 事件):

| SSE 客户端数 | TokenMonitor CPU(单核%) | 各客户端 system 事件数 | WS 变化 |
|---|---|---|---|
| 1 | 3.9 | 7 | 132.9 MB |
| 3 | 4.2 | 7, 7, 7 | — |
| 5 | 2.8 | 7, 7, 7, 7, 7 | 133.7 MB(+0.8 MB) |

- **扇出正确性:每个客户端都收到全部 system 事件**(7 条/10s ≈ 2s 节拍,1/3/5 客户端下均为 7)→ 无丢发、无串台(与单测 `TestSSEHubFanout*`/多客户端隔离一致)。
- **CPU 不随客户端数线性增长**:2.8–4.2% 处于同一噪声带(测量为 10s 窗口 Get-Counter,背景负载本身波动);5 客户端仅 +0.8 MB WS。扇出成本 ≈ 每事件一次序列化 + N 次写,事件体积 1.26 KB 时 N≤5 可忽略。

**1/3/5 × 500/2000/5000ms 矩阵**:实测了关键档——客户端扩展 @2000ms(上表)、间隔切换 @1 客户端(§2)。其余组合**未测**;估算:5 客户端 @500ms → 扇出 5×2 事件/s×1.26 KB ≈ **12.6 KB/s**,CPU 按 4.89%(500ms 单客户端)+ 扇出平坦外推 **<10% 单核**(估算,非实测)。

## 4. 历史环内存预算(冻结 §17:<5 MB)

结构性论证(代码常量,非堆测量):

- 每序列上限 `histMaxPerSeries = 16384` 点(`internal/collector/hardware/history.go:27`),保留窗 `histRetention = 1h`(history.go:24);
- 每点 `histPoint` = int64 ts + float64 value = **16 B** → 单序列最坏 16384×16 B = **256 KiB**;
- 序列数 = 3×GPU 数 + 2(本机 2 GPU → 8 条:gpu_util/gpu_mem/gpu_temp ×2 + cpu + mem)→ 最坏 **8 × 256 KiB = 2 MiB**;
- **2 MiB < 5 MB 预算 ✓**(即使 4 卡也仅 14 序列 ≈ 3.5 MiB,仍达标)。
- 查询侧降采样上限 `histMaxPoints = 600`(history.go:29)→ REST/SSE 单次响应体积有界(600 点 × HistPoint JSON ≈ 数十 KB)。

## 5. 其它观察

- **V100 core_clock 瞬态 0 MHz**:基线 10 次 REST 采样中 2 次读 0(07:02:51、07:03:01),零率 20%(对账 §4 怪癖 1;NVML 直通,非性能问题,但会影响图表观感——建议 lead 决策是否在 provider 层重试)。
- GPU0 功率 20s 内 135.8–167.4 W 波动(99% 负载),利用率 97–100%——采样管道本身未引入额外波动。
- samples 计数 1273→1282(基线 20s,+9 ≈ 10 个 2s tick)→ 采集无丢拍。

## 6. 结论与建议

| 冻结 §17 判据 | 结果 |
|---|---|
| tick 不漂移 | ✅ 三档间隔偏差 ≤ ±1 ms(500/5000ms 档 min=max,零漂移) |
| 间隔热更新下一 tick 生效、不重建、不清历史 | ✅ 差分精确跟踪新间隔,samples 单调 |
| 多客户端 SSE 各收各的 | ✅ 1/3/5 客户端每端均收全 7 事件/10s |
| SSE 体积有界 | ✅ system 事件 1260–1264 B(稳定);snapshot 260 KB 一次性/连接(注记) |
| 历史环 <5 MB | ✅ 结构性 ≈2 MiB(8 序列×256 KiB 上限);4 卡 ≈3.5 MiB 仍达标 |
| 进程资源平稳 | ✅ WS 132.8 MB 零增长、句柄 +1/20s、CPU 3.59% 单核(空闲采集) |

**建议(交 lead,未越界改码)**:① 加 `net/http/pprof`(如挂 `/debug/pprof`,debug build 或设置开关)以便测 Go 堆/goroutine;② V100 core_clock 读 0 的 provider 层重试或 0→null 决策;③ snapshot 260 KB 若随 token 历史增大,考虑按需化。