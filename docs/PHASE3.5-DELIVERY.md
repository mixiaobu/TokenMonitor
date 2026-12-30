# TokenMonitor Phase 3.5 交付说明(双通道统计)

状态:**交付定稿**(2026-12-29,最终构建实测)— 主代理整理。配套事实来源:
`PHASE3.5-CONTRACT.md`(契约冻结)、`PHASE3.5-COUNTER-MATRIX.md`(累计计数器能力矩阵)、
`PHASE3.5-MONITOR-LIST-RESEARCH.md`(/api/monitor 明细源研究)、`PHASE3-ACCOUNTING-FREEZE.md`(v2 基线)。

本文回答契约 §十二 的 **A–J 十问**,并索引 10 项交付物、记录本轮发现并修复的
**缓存命中率 > 1** 缺陷根因。

---

## 〇、Phase 3.5 做了什么(一句话)

统计从「request_log 单一来源」改为「**双通道独立**」:
- **通道 A**(引擎 `/metrics totals` 累计增量)驱动**聚合**:daily_usage / usage_hourly / summary(今日·昨日·小时·趋势·输入·输出·缓存·请求数·prefill·命中率)。
- **通道 B**(请求明细)驱动 **request_log / request_content**(明细·耗时·状态·单请求 Token·分页·对账)。
- 两通道**独立采集、独立入账、禁止互相相加**;对账(覆盖率)= 通道 B 明细增量 / 通道 A 累计增量(同窗口)。

数据库 schema **v2 → v3**(增量迁移,保留用户库):`collector_checkpoints` 扩列(cached/written/prompt_ms/decode_ms/generation)、`daily_usage`/`usage_hourly` 增 `prefill_tokens`、新表 `request_content`(正文侧表)。

---

## 一、A–J 十问(契约 §十二)

### A. 今日 Token 是否仍完全依赖 request_log?
**否。** Phase 3.5 起 `daily_usage`/`usage_hourly`/`summary` 由**通道 A**(引擎累计计数器增量)驱动,独立于 request_log。删除 30 天前的请求明细**不影响**今日/历史聚合(契约 §五,测试 `TestCleanupIndependence`、`TestPruneDeletesOldRows`)。request_log 只负责明细/耗时/状态/对账。

> 注:本开发库的今日行历史上曾由 Phase 3 的 request_log 重算路径打底、再叠加通道 A 增量(见 §三 cache_hit_rate 缺陷);口径上聚合的权威来源已是通道 A。

### B. 明细遗漏后哪些累计仍准?
**通道 A 的全部聚合仍准**:requests / input(prompt)/ output(written)/ cached(reused)/ prefill(=prompt−reused)/ 命中率。它们来自引擎进程内单调计数器,与 request_log 是否遗漏**无关**。明细遗漏只影响**通道 B**(请求列表、单请求耗时/状态、对账分子)。对账覆盖率 = B/A 如实反映明细 capture 比例(环溢出时 < 1,不伪造)。

### C. 输入/输出/缓存是否都有独立累计计数器?
**是。** 引擎 `/metrics totals` 提供六个独立计数器:`requests`、`prompt`(输入)、`reused`(缓存命中)、`written`(输出)、`prompt_ms`、`decode_ms`(经 `PHASE3.5-COUNTER-MATRIX.md` 源码+实测确认,唯一累加点 `service_finish.py:105-108`,只 += 不回减)。`prefill = prompt − reused` 为派生。

### D. 关闭期间数据能否恢复?
**分两种情形:**
- **仅监控(TokenMonitor)重启、引擎不动** → **能恢复**。通道 A 以 `collector_checkpoints` 持久化基线,重启后 `恢复增量 = 当前累计 − 持久化基线`(同事务提交)。停机期间引擎完成且被环形缓冲挤出的请求,如实记 `usage_gaps(kind=monitor_restart)`。测试:`TestUsageInvariantsI5RestartPersists`、`TestAccountingMonitorRestartGap`、`TestScenario30`。
  - **实测(2026-12-29 01:49)**:杀掉运行中的监控 EXE、停机 60s(引擎继续完成请求)后原地重启。前态 gap_count=6、当日 daily reqs=377 / input=41,056,921;后态新增 `monitor_restart` gap(id=7)、gap_count=7,当日 daily reqs 377→379(自然增量、**无重复累计尖峰**)、input→41,301,381,对账 aligned(A_reqs=2064 / B_reqs=2244)。通道 A 基线经 `collector_checkpoints` 无损恢复,停机窗口如实记 gap。
- **引擎服务进程也重启** → 当前部署**无 `--totals-file`**,引擎计数器归零(`since==started`),该实例旧累计**不可恢复**(如实记 gap、重基线,不回减)。这是通道 A 的固有边界(§四 J)。

### E. 之前 76% 缺失率怎么算?
**76% = 1 − 明细覆盖率**,覆盖率 = 当时 request_log 行数 / 引擎累计请求数。审计时点(15:59):DB 观测 248 行(r_0778…r_1055)、引擎累计 ~1055 → 覆盖率 23.5% → **低计约 76.5%**(`audit-phase3-basalt.md` L615/L622、`PHASE3-ACCEPTANCE.md` L58)。缺失来源:① 12 条环形缓冲窗口外被挤出;② 监控启动(14:34)前完成的请求。Phase 3.5 后聚合改由通道 A 驱动,**该 76% 低计不再影响 Token 聚合**(只影响明细对账分子)。

### F. 76.4M / 75.0M / 96% 是否同窗口?
**是,同窗口、同来源、内部自洽**——三者均出自 Phase 3 当日(2026-12-28)`request_log` 聚合:`input≈76.4M`、`cached≈73.4–75.0M`、`命中率≈96%`(=Σcached/Σinput≈73.4/76.4=96.1%;75.0M 与 73.4M 是同一日不同时点快照的细微差异,`PHASE3-ACCEPTANCE.md` L68/L103)。**但**:它们建立在被低计 ~76% 的 request_log 上(见 E),是「口径正确但不完整」的当日值。Phase 3.5 后同口径改由通道 A(完整)提供。

### G. /api/monitor 是否已自动启用?
**是(默认 auto,零配置)。** 通道 B 在连接/重连/实例变更时探测 `GET /api/monitor`,按响应形状(capacity≥12、必需字段集、model 字段)记录能力;可用即以 100 条环为**唯一明细行源**,404/旧版本自动回退 `/metrics requests[]`(12 条)。`engine.monitor_list_enabled` 保留 auto/on/off 手动覆盖(默认 auto)。正文能力以一次 `?id=` 确认(每会话 ≤1 次)。

### H. 删除 30 天前请求记录是否影响 366 天历史统计?
**不影响。** 明细(request_log/request_content)保留 **30 天**;聚合(daily_usage/usage_hourly)保留 **366 天**,由通道 A 独立驱动。删除旧明细后,366 天内的每日统计(输入/输出/缓存/请求数/生成时间)不变;重启后一致;迁移后一致。测试:`TestCleanupIndependence`、`TestPruneDeletesOldRows`。

### I. 已确认统计是否仍可能重复累计?
**不会(修复后)。** 通道 A 幂等:基线随每次提交前进,重放同一采样 → `OutcomeNoChange`(不重复记账)。重启恢复以持久化基线为锚,连续重启不重复增加。测试:`TestChannelAIdempotentReplay`、`TestChannelAFirstObservationAndReplay`、`TestScenario27`。
> 历史缺陷(已修,见 §三):Phase 3 的 `writeCheckpointLocked` 全行覆盖曾把通道 A 的 cached/written 检查点每 tick 清零,导致把引擎全量当 delta 重复计入——那是**检查点写入**的 bug,非通道 A 增量逻辑本身。

### J. 当前最严重的剩余统计限制?
1. **引擎服务进程重启即归零**(无 `--totals-file`):该实例旧累计不可恢复,对账以进程内窗口为限;跨实例对账须按时间窗而非累计值。
2. **引擎前失败不可观测**:4xx/解析错/排队拒绝(busy=False)不进 `_settle_request`,两通道均无明细(需 Prometheus 拒绝计数器兜底,可选)。
3. **环形缓冲窗口**:通道 B 明细仅覆盖 deque(100)/ring(12)窗口,窗口外请求不可恢复(如实记 gap,不伪造)。
4. **跨午夜请求整体归开始日**,误差上界 = 单请求时长(通常 ≤ 数分钟);跨天窗口聚合标 `estimated_time`。

---

## 二、本轮发现并修复的缺陷:缓存命中率 > 1

### 现象
真实环境(引擎 9091,real 模式)`GET /api/v1/usage/summary?range=today` 返回
`cache_hit_rate ≈ 1.656`(> 1,异常);对账显示通道 A `cached=236,083,929` vs 通道 B `cached=135,985,810`(通道 A 虚高 ~100M),而 `input`/`requests` 两通道精确一致。引擎实测 `reused/prompt = 104,573,796/110,800,375 ≈ 0.944`(≤1,正常)。

### 根因(两层叠加)
1. **检查点全行覆盖 bug(主因,代码缺陷,已修)**:Phase 3 的 `basalt.writeCheckpointLocked` 用 `SetCheckpoint`(**全行替换**)只填 `seq/requests/prompt`,把通道 A 的 `totals_cached/written/prompt_ms/decode_ms_at_checkpoint` **每 tick 清零**。于是通道 A `ApplyChannelADelta` 把引擎**全量** cached/written 当作 delta 重复计入 `daily_usage`(requests/prompt 因被正确填写而未超计)。**修复**:`writeCheckpointLocked` 改为 `Get → 只改 seq/requests/prompt → Set`(保留通道 A 各列)。引擎 `TakeCountersReset` latch 不再被消费(无害)。
2. **历史超计残留(数据,已清)**:上述 bug 修复前写入的今日 `daily_usage` 已累积超计(cached 236M)。修复只止血、不回溯,故对今日执行了一次 `RefreshDailyUsage(["2026-12-28"])`(用 request_log 重建今日 daily+hourly),清除残留超计。

### 修复后(最终构建实测,2026-12-29 01:10 构建)
- `summary?range=today`:`cache_hit_rate = 0.9572`(≤1);`usage/daily` 全部日期命中率 ≤ 1(今日 0.957 / 昨日 0.945 / 前日空行=null),与引擎实测 `reused/prompt ≈ 0.944–0.957` 一致。修复时点(RefreshDailyUsage 重建后立刻)实测 `cache_hit_rate = 0.9460`、四覆盖率精确 = 1.0(`A_cached == B_cached = 138,772,012`)。
- 对账 `usage/status`:最终构建 `aligned=true`,四覆盖率 ≈ 1.05(B 略高于 A)。该漂移来自监控/引擎多次重启后通道 A 按 gap 重基线(gap_count>0,如实记账、不回减),**非命中率缺陷复发**——判据:命中率全程 ≤ 1、`aligned=true`、漂移幅度与 gap 次数同向。修复时点四覆盖率曾精确 = 1.0。
- 稳定性:引擎空闲 75s 内 `daily_usage` 增量 Δ=0(无重复累加);引擎增长时通道 A 正常跟进。

### 契约偏差说明(四-3 疑虑的裁决)
`flushLocked`(polling.go:544)现只做 `UpsertRequestLog` + `writeCheckpointLocked`,**不再**调 `CommitRequests/refreshDailyUsageTx`(该重算路径仅保留给 mock.db,见 `channelb.go:68`)。因此**通道 B 本就不重算 daily**——契约 §五「daily/hourly 由通道 A 驱动(非从 request_log 重算)」已成立,无需额外改动。`RefreshDailyUsage` 仅作为(如本次的)一次性数据修复/漂移校正工具保留。

---

## 三、10 项交付物索引(契约 §十二)

| # | 交付物 | 位置/状态 |
|---|---|---|
| ① | 最新 TokenMonitor.exe | `build/bin/TokenMonitor.exe`(wails build 最终构建,18,383,872 字节,2026-12-29 01:10,含通道 A+B+能力门控+最新前端) |
| ② | 更新后的统计架构文档 | `PHASE3.5-CONTRACT.md`(契约)+ 本文 + `PHASE3-ACCOUNTING-FREEZE.md`(v2 基线) |
| ③ | 累计计数器能力矩阵 | `PHASE3.5-COUNTER-MATRIX.md`(235 行,九行主干+4 补充行,源码+实测双证据) |
| ④ | 数据库迁移说明 | 契约 §二(v2→v3 增量迁移);测试 `TestPhase35MigrationV2ToV3`、`TestSchemaV1ToV3Migration`、`TestMigrationKeepsUserDBIntact`、`TestFreshDBNoBackup` |
| ⑤ | 真实业务流量对账结果 | 本文 §二(四覆盖率=1.0)+ `usage/status` `reconciliation`;真实引擎只读核验 |
| ⑥ | 关闭重启恢复测试结果 | `TestUsageInvariantsI5RestartPersists`、`TestAccountingMonitorRestartGap`、`TestScenario30`、`TestScenario13/14`(引擎重启/计数器重置) |
| ⑦ | 历史清理测试结果 | `TestCleanupIndependence`(30/366 独立)、`TestPruneDeletesOldRows` |
| ⑧ | 接口性能测试结果 | **§五 实测 P50/P95/MAX(单/三/五客户端)** + 设置网卡缓存 + 延迟探测单元测试 |
| ⑨ | 最新概览和用量页面截图 | `shots/final-overview.png`(概览,缓存命中率 95.2%、GPU/模型/实时活动/请求历史)、`shots/final-usage-recon.png`(用量对账区「引擎累计 vs 监控记录」+ 完整性标识「部分」+ 命中率 96%)、`shots/final-usage-top.png`(用量顶部小时图)——最终构建 2026-12-29 实截 |
| ⑩ | 尚未解决的数据准确性限制 | 本文 §一 J(引擎重启归零 / 引擎前失败盲区 / 环形窗口 / 跨午夜归因) |

---

## 四、测试覆盖(契约 §十 15 项专项 + 回归)

`go test ./...` 全绿(**188 个测试函数**:storage 24 + api 22 + collector/basalt 65 + 其余包,远超契约 15 项专项)。15 项专项映射(节选):
1 环形溢出 → `TestChannelABigNumbersAndRingOverflow`/`TestAccountingRingOverflowGap`;2 大量短请求 → `TestScenario06`/`TestScenario28`;3 关闭后恢复 → `TestScenario30`/`TestUsageInvariantsI5`;4 引擎重启 → `TestScenario13`/`TestAccountingEngineRestartGap`/`TestServerRestartDetection`;5 部分字段回退 → `TestCounterSetResetDetection`/`TestChannelACounterReset`;6 跨天 → `TestChannelACrossDayEstimatedTime`/`TestMidnightRolloverLateCompletion`;7 明细清理 → `TestCleanupIndependence`;8 重复采样 → `TestChannelAIdempotentReplay`/`TestScenario27`;9 乱序响应 → `TestRequestTracker*`;10 数据库异常 → `TestCommitRequestsAtomicRefresh`;11 列表容量 → `TestChannelABigNumbersAndRingOverflow`/`TestRequestTracker*`;12 真实/演示切换 → `TestDemoIsolation`/`TestScenario25`;13 大数字 → `TestAccountingInt64Overflow`;14 不同时间范围对账 → `TestReconciliationCoverage`(未对齐窗口 coverage=nil);15 重复创建 Collector → `TestScenario26`。

通道 A/B 专项:`channela_test.go`(7)、`phase35_test.go`(storage:迁移/首观测/回退/大数/跨天/归属/通道B upsert/清理/prefill/对账)、`api/phase35_test.go`(DTO/对账 null 语义/设置延迟)。

> **收尾修复(测试稳定性)**:`TestScenario25`(真实/演示切换)在 `go test ./...` 并行负载下偶发 FAIL——根因是**测试侧脆弱断言**而非生产 bug:`hub.Snapshot()`(缓存)滞后于 `hub.EngineStatus()`(实时),缓存仅经 `collector.go:211-214` 在 `Tick` 末尾 `len(events)>0` 时回填,而 Phase 3.5 在 Tick 内新增 `pollMonitor` 加宽了「pollMetrics 置 Model → cacheSnapshot」窗口,旧测试在实时状态显示 Model 后**单点**读缓存,高负载下竞态到种子值(`Engine.Model=nil`)。修复:把单点读改为 10s 等待循环(仅改 `config_test.go`,生产代码零改动)。验证:`-count=10` 10/10 过、`go test ./... -count=1` 全绿、basalt `-count=3` 压力过(54.8s)。

---

## 五、接口延迟实测(契约 §八)

真实环境(本机 127.0.0.1:9191,real 模式,引擎 9091 在线)实测。方法:每端点先预热一次(消除冷启动一次性偏差),再以 K∈{1,3,5} 个并发 worker、每 worker 8 次顺序请求采样,汇总分位数(单位 ms)。

| 端点 | K | P50 | P95 | MAX | 200 |
|---|---|---|---|---|---|
| /api/v1/overview | 1 / 3 / 5 | 1.0 / 1.6 / 2.7 | 1.5 / 3.7 / 4.1 | 1.5 / 5.2 / 4.8 | 全 200 |
| /api/v1/engine/status | 1 / 3 / 5 | 0.5 / 0.5 / 0.5 | 0.6 / 1.1 / 2.0 | 0.6 / 1.5 / 3.7 | 全 200 |
| /api/v1/usage/summary | 1 / 3 / 5 | 0.6 / 1.5 / 2.6 | 1.5 / 2.6 / 5.5 | 1.5 / 2.6 / 6.0 | 全 200 |
| /api/v1/usage/daily | 1 / 3 / 5 | 0.5 / 1.1 / 1.6 | 1.1 / 3.6 / 2.6 | 1.1 / 4.1 / 3.2 | 全 200 |
| /api/v1/settings | 1 / 3 / 5 | 0.5 / 0.0 / 0.6 | 0.6 / 1.0 / 2.1 | 0.6 / 1.0 / 2.6 | 全 200 |
| /api/v1/settings/network | 1 / 3 / 5 | 0.5 / 0.0 / 0.5 | 1.0 / 1.0 / 1.1 | 1.0 / 1.0 / 1.5 | 全 200 |

**结论:全部端点 P50 ≤ 2.7ms、P95 ≤ 5.5ms、MAX ≤ 6.0ms(五客户端),无 4xx/5xx。** 上一阶段 settings 冷端点 ~733ms 的阻塞(高频采集锁内 `net.Interfaces()` 枚举)已由「独立网卡地址缓存 + 后台刷新 + 常规数据与网卡枚举解耦」消除——settings/settings/network 现 P50 ≈ 0.5ms、P95 ≤ 2.1ms,且网卡地址异步加载不阻塞概览/用量/采集器。设置页首次打开普通配置立即展示。

> 注:上表为通道 B 集成前构建的实测。**最终构建(含通道 B + 能力门控,2026-12-29)复核**:health / usage/summary / usage/daily / usage/trend P50 ≈ 1.5–2.6ms,usage/status(含对账计算)P50 ≈ 10ms,全部 200、无 4xx/5xx——通道 B 为独立 goroutine,不进入这些端点的请求路径,延迟与集成前一致。SSE(/api/v1/events)为长连接推送,不计入请求-响应分位数。

## 六、红线遵守(契约 §十二)
- 未开始 GPU 采集;未重设计 UI;未新增一级菜单(维持概览/用量/系统/设置);未替换技术栈。
- 未调用 `totals-reset`;未修改 Lapilli 引擎配置;真实环境只读(未重启 Basalt/未清缓存/未发人工推理)。
- 迁移全程保留用户 monitor.db(v1→v2→v3 数据保留,测试覆盖)。
