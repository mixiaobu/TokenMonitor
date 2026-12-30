# Phase 3 统计口径冻结文档

状态:**草案 v0.1**(2026-12-28)— 主代理冻结,待 audit-basalt 实测核验回填 §10 后升级为 v1.0。
本文档是 Phase 3 所有统计实现、API、UI 与测试的**唯一口径来源**。任何口径变更必须:先改本文档 → 再改代码 → 同步测试。违反本文档的实现视为缺陷。

---

## 0. 背景与问题陈述

Phase 2 交付后用户提出六项统计质疑(2026-12-28):

1. 总览卡 8,926,807 的来源不明(疑似演示数据);
2. 设置显示"保留请求 30 天",但无按天统计页面,无法查看每日 token;
3. 无法判断请求明细是"引擎累计"还是"本次监控累计";
4. 重启程序或引擎后是否重复累计未知;
5. 无小时趋势、缓存统计、平均生成速度按天统计;
6. 统计口径、归因策略、完整性状态未文档化。

**DB 审计结论(2026-12-28 15:33 备份,monitor.db):**
- 库内是**真实数据**:136 条 request_log 行,全部 `completed`,模型 Qwen4-35B-A3B,单一引擎实例 `1798427870-1c40dc310a-1798427870`(since==started,无更早归档)。
- 时间窗 14:34–15:32;当日 daily_usage:total=11,952,391、input=11,741,538、output=210,853、cached=11,377,472、requests=136。
- 引擎实例自 11:17 启动累计处理 ~943 个请求(r_0943),监控只记录到 14:34 起的 136 条——**环形缓冲(12 条)窗口外、监控启动前完成的请求永久缺失**。这是采集器设计使然(首次观测建立基线、增量入队),不是 bug,但必须向用户如实呈现(§5 完整性标记)。
- 8,926,807(15:04 时点)= 当时 `request_log` 当日行 `total_tokens` 之和。它**不是**引擎开机以来累计,而是"监控开始记录以来、未超出环形缓冲窗口"的当日部分聚合。

---

## 1. 事实来源与版本锚定(唯一事实来源清单)

| 来源 | 版本/锚点 | 用途 |
|---|---|---|
| lapilli-v100 上游源码 | `C:\Users\mixiaobu\Desktop\ai\lapilli-v100`(tag/release 待 Agent A 记录) | token 记账语义的最终解释者 |
| PHASE2-CONTRACT.md §2/§3/§9 | 本仓库 docs/(295 行,18 条规则带 file:line) | 已核验的引擎接口事实 |
| Basalt 引擎实例 | 0.10.0 @ 127.0.0.1:9091,commit 1c40dc310a | 运行时实测样本 |
| monitor.db 备份 | `LlamaMonitor\backups\monitor-pre-phase3.db`(2026-12-28 15:33) | 真实数据基线 |
| 本文档 | v0.1 草案 | 口径冻结 |

**版本记录要求**(Phase 3 验收项):实现 PR/提交信息中必须记录 lapilli tag、Basalt 0.10.0、本文档版本号。引擎升级后必须重跑 §10 核验清单。

---

## 2. Token 记账口径(S1,引用 PHASE2-CONTRACT §3 + DB 样本验证)

以下规则全部已经上游源码确认(规则编号对应 PHASE2-CONTRACT §3),Phase 3 实现不得偏离:

1. **input(=prompt_tokens)包含 cached(reused)**。三处上游证据;DB 样本验证:r_0943 input=100,471、cached=95,916、prefill=4,555=100,471−95,916 ✓。
2. **total = input + output**。cached 是 input 的子集,**绝不重复相加**。样本:100,471+2,436=102,907=total ✓。
3. **output(=written)包含被接受的 MTP 草稿 token,不含被拒绝草稿**(service_finish.py:88-150)。
4. **reasoning token 是 output 的子集**(单独上报,不另计)。
5. **工具调用产生的 token 计入 output**。
6. **记账时点=请求完成时**。取消请求按部分 prompt 记账(min(len(ids), reused+read),仅 cancel 且引擎报 prompt_read)。进行中的请求不产生 usage 行。
7. **所有 API 协议路径共用同一记账点**(不存在绕过记账的协议)。
8. **totals 跨引擎进程重启的保留是有条件的**(audit-basalt 核验,service_core.py:484-512):仅当引擎以 `--totals-file` 启动时,per-model archive 才在启动时合并(totals.py:21-39,total_add_saved)。**当前部署没有 totals 文件**(无 --totals-file 也无 --config,totals_path_of 返回 None)→ **引擎重启后 prompt/reused/written/requests 全部归零**。因此监控的请求计数唯一权威是 request_log 明细行(持久),totals 只用于进程内对账;引擎重启 = 新实例 ID + 对账基线重置(§4)。
9. **严禁调用 POST /api/totals-reset**(handler.py:1211-1224)。若检测到计数器回退(外部重置),记录 gap,绝不回减已记账数据。
10. **requests[].prompt_ms 单位毫秒**,度量本次新读 prompt 时间;prefill 速率=(prompt_tokens−reused)/(prompt_ms/1000)。
11. **live.generated 是单请求(最新)计数,不是聚合**;idle 时全 None。不得用作累计。
12. **live.tok_s = 全部解码中请求 2s 滑动窗口速率之和**(RATE_WINDOW_S=2.0);**prefill_tok_s_mean 仅 busy 时有值**。
13. **engine 返回 None 一律按"不支持"处理,绝不当 0**(§3-⑰)。
14. 多轮会话的 prompt 是全量(含历史),seen 也是全量——**不存在增量差值可减**,请求间不可做去重扣减。

**采样验证要求**(Agent A,§10):以上规则在 Basalt 0.10.0 实测样本上复核,结果记入 §10。

---

## 3. 归因与时间边界(S2)

### 3.1 日界
- 日界 = **用户本地时区**(本机 Asia/Shanghai)的自然日 [今日 00:00, 次日 00:00)。`storage.TodayBounds` 已用 `AddDate(0,0,1)`(DST 安全)。
- **缺陷修正**:`storage.dailyUsageDayRangeMS` 现用 `start+24h`,跨 DST 时区会错一小时。Phase 3 统一改为 `AddDate(0,0,1)` 实现(中国无 DST,但实现必须时区无关地正确)。

### 3.2 请求归因(冻结决策)
- **一条请求记录(tokens + 计数)整体归因于其开始日**(引擎提供的 `requests[].time`,epoch 秒)。
- 理由:① `time` 是唯一精确的引擎事件时间戳,`duration_s` 是派生值且可能缺失/为 0;② 完成时间归因依赖"监控观测到完成的时刻",监控宕机/轮询延迟会使归因漂移,开始时间不漂移;③ 计数与 token 用同一边界,总览/汇总/趋势/每日表天然一致。
- **跨午夜请求**(时长 typically ≤ 数分钟):整体计入开始日。误差上界=单请求时长,已在 UI 完整性说明中披露(§6)。spec §8 的"请求数建议按完成时间"为建议而非强制,本决策是 spec 允许的"明确选择并记录归因策略"。
- request_log 保留 `started_at`(=time)与 `ended_at`(=time+duration_s)两列;聚合一律用 `started_at`。

### 3.3 加权平均(冻结,修正现有实现)
- **平均生成速度 = Σoutput / Σdecode_time**,仅统计 decode_time>0 且 output>0 的行;**无任何有效行时返回 null**(不是 0)。
- 现状 `Aggregate.AvgDecodeTokS()` 是逐请求速度的算术平均,**违反本口径,Phase 3 必须改**。
- 缓存命中率 = Σcached / Σinput;**Σinput==0 时返回 null**。
- decode_time_ms 的列内来源(现实现从 requests[] 推导)需在 §10 用真实样本核验公式后锚定。

### 3.4 小时/日聚合
- usage_hourly:按本地日+小时分桶,与 daily_usage **在同一事务内从 request_log 重算**(单一事实源=request_log,两张表都是物化视图,不可能漂移)。
- 触发点:每次 commit 请求行后刷新当日小时桶+当日/昨日日桶;跨午夜后首次轮询刷新昨日(不依赖新请求到达);SSE 推送跨日事件后前端重拉。
- 趋势接口:`/usage/trend` 今日/昨日→hour 粒度,7d/30d/custom→day 粒度(现有 resolveGranularity 规则保留)。

---

## 4. 重启计数与实例标识(S3)

### 4.1 实例标识
- 实例 ID = `<totals.since>-<build.commit>-<totals.started>`(现状已如此,保留)。
- 请求行主键 = `<instance_id>:<requests[].id>`(如 `1798427870-1c40dc310a-1798427870:r_0943`)。r_NNNN 每引擎进程从 1 递增,实例 ID 隔离不同进程 → **全局无冲突**。
- `INSERT OR REPLACE` 幂等:监控重启后首次轮询会重新看到环形缓冲内 ≤12 条请求,id 不变 → REPLACE 无副作用,不重复累计。

### 4.2 三种重启场景(冻结行为)
| 场景 | 行为 | 结果 |
|---|---|---|
| **监控重启**(引擎不动) | seen 集清空→环形缓冲 ≤12 条重发(幂等);计数器基线重置→首次 delta=0(不重复);检查点表恢复→对账 totals.requests 增量 vs 新观测行数,缺口>0 记 gap(ring_overflow/monitor_restart) | 不重、监控停机期间被环形缓冲挤掉的请求**不可恢复**,如实记 gap |
| **引擎重启**(新进程) | commit/started 变→新实例 ID;旧实例在途请求无完成记录→**不补记**(spec:不得把暂时不可见当作完成);检测到 totals.requests 归零→重置基线,记 gap(engine_restart);新进程请求正常入队 | 在途请求丢失规模未知(引擎无历史日志),记 gap 并披露 |
| **计数器回退**(外部 /api/totals-reset 或存档损坏) | 检测 totals 任一键减小→重置基线、记 gap(counter_reset)、**绝不回减** request_log | 已记账数据永不回退 |

### 4.3 对账(每轮轮询)
- `totals.requests`(引擎进程内累计,跨监控重启保留)与基线差值 = 理论新增完成数;与本轮实际入队行数比对。差值>0 → 环形缓冲溢出,gap(ring_overflow, 数量)。
- 对账结果写入 collector_checkpoints(每实例一行,滚动更新):last_request_id_seq、totals_requests_at_checkpoint、totals_prompt_at_checkpoint、updated_at。
- **totals 与明细的已知偏差**(spec §7.1 要求披露):① totals 含引擎重启前归档(明细只含监控记录的);② totals.requests 引擎重启归零;③ 明细受 12 条环形窗口限制。UI 在用量页显示"引擎累计(自 <since>) vs 监控记录(自 <first_recorded_at>)"两个数并说明差异来源。

---

## 5. 数据模型与完整性(S4)

### 5.1 表结构(Phase 3 增量迁移)
现有(monitor.db / mock.db 同构):`daily_usage`、`request_log`、`metrics_history`。
新增:
- `schema_version(version INTEGER PRIMARY KEY, applied_at)` — 迁移版本记录;v1=Phase 2 基线,v2=Phase 3 增量。迁移启动时按序执行,旧库可升级(验收项)。
- `usage_hourly(period TEXT, day TEXT, hour INTEGER, input_tokens, output_tokens, cached_tokens, total_tokens, requests, decode_ms, PRIMARY KEY(period,day,hour))` — period='hour';与 daily_usage 同事务重算。
- `engine_instances(instance_id TEXT PRIMARY KEY, engine_since INTEGER, commit TEXT, started INTEGER, first_seen_at, last_seen_at, totals_requests_at_first_seen, restart_count INTEGER)`。
- `collector_checkpoints(instance_id TEXT PRIMARY KEY, last_request_id_seq INTEGER, totals_requests_at_checkpoint INTEGER, totals_prompt_at_checkpoint INTEGER, updated_at)`。
- `usage_gaps(id INTEGER PRIMARY KEY, kind TEXT, -- monitor_restart|engine_restart|ring_overflow|counter_reset|timer_miss|unattributed
  instance_id TEXT, day TEXT, start_ts INTEGER, end_ts INTEGER, affected_estimate INTEGER, note TEXT, recorded_at)` — 采集缺口如实记录,永不静默。
- `daily_usage` 增列:`completeness TEXT`('complete'|'partial'|'empty')、`gap_count INTEGER`。usage_hourly 同。
- `request_log` 增索引:`idx_request_log_started(started_at)`、`idx_request_log_status(status)`、`idx_request_log_instance(instance_id)`(筛选/分页性能)。

### 5.2 完整性状态(UI 必须呈现,spec §7.2)
用量页页头显示:数据目录、monitor.db 路径、**统计开始时间**(first_recorded_at = MIN(request_log.started_at))、当前采集间隔、最后采集时间、最后错误、保留天数、引擎连接状态。每日表/小时表每行带完整性标记;存在 gap 的日期标 `partial` 并可展开看 gap 明细。

### 5.3 保留策略(冻结)
- request_log:`request_retention_days`(默认 30,1-3650);**分批删除**(每批 ≤1000 行,循环至清)、**启动延迟 30s 首跑**、之后每小时;删除边界=本地日界(只删 < 今日−(N−1) 天的行,绝不碰今日)。
- metrics_history:`history_retention_days`(默认 366),同分批策略。
- daily_usage/usage_hourly/engine_instances/collector_checkpoints/usage_gaps:**不删除**(体量小,是口径解释的依据)。
- demo 模式只清理 mock.db。

---

## 6. API 冻结清单(S5)

### 6.1 现有路由(Phase 2 已交付,保持兼容)
```
GET  /api/v1/health                      GET  /api/v1/usage/summary?range=today|yesterday|7d|30d|custom&from&to
GET  /api/v1/overview                    GET  /api/v1/usage/trend?range&granularity=hour|day
GET  /api/v1/engine/status               GET  /api/v1/usage/daily?from&to&page&page_size&sort&order
GET  /api/v1/engine/requests             GET  /api/v1/usage/requests?from&to&page&page_size&sort&order
GET  /api/v1/engine/throughput?window    GET  /api/v1/system
GET  /api/v1/system/history?metric&window&gpu   GET/PUT /api/v1/settings   POST /api/v1/engine/test
SSE  /api/sse(现有推送通道)
```

### 6.2 Phase 3 扩展/新增(冻结名称与字段)
- `GET /api/v1/usage/status`(新):`{data_dir, monitor_db, mock_db, demo_mode, schema_version, collector:{mode, engine_url, connected, last_poll_at, last_metrics_at, last_error, metrics_interval_ms, slots_interval_ms}, first_recorded_at, retention:{request_days, history_days}, recent_gaps:[...], engine:{since, commit, started, totals_requests, totals_prompt, totals_cached}}`。
- `GET /api/v1/usage/hourly?date=YYYY-MM-DD`(新):当日小时桶(读 usage_hourly,缺失时实时聚合兜底)。
- `GET /api/v1/usage/summary` 扩展:`cache_hit_rate`(number|null)、`avg_decode_tok_s` 改加权(§3.3)、`decode_sample_count`、`first_recorded_at`、`completeness`。
- `GET /api/v1/usage/daily` 扩展:每行 `cached_tokens`、`cache_hit_rate`、`completeness`、`gap_count`(DailyStat DTO 现省略 cached,必须补)。
- `GET /api/v1/usage/requests` 扩展:查询参数 `model`、`status`(completed|interrupted|failed)筛选;行 DTO 补 `ttft_ms`(若未含)。
- `GET /api/v1/overview` 扩展:`usage_started_at`(首条记录时间,UI"统计自 14:32 开始"提示)。
- 所有响应的错误格式保持 `{error:{code,message}}`;数字大值 UI 必须可悬停看全值(spec §10)。

### 6.3 一致性不变量(每轮验收必测)
- I1:`overview.today` == `usage/summary?range=today`(同一 Aggregate,现状已保证)。
- I2:`Σ daily_usage(区间)` == `Σ usage_hourly(区间)` == `summary(区间)` == `Σ request_log(区间)`(同事务重算保证)。
- I3:`requests` 计数 == 区间内 request_log 行数(所有终态:completed+interrupted+failed 都计数——取消请求也消耗了 token;UI 分状态展示)。
- I4:加权平均 == Σoutput/Σdecode_time(有效行)。
- I5:监控重启前后 I1-I4 全部保持(重启不重、不丢已记录数据)。

### 6.4 存储层签名与 DTO 变更(内核与 API 的共同契约)

`internal/model/types.go` 变更(主代理负责,API 子代理直接使用):
```go
// TodayStats/UsageSummary/DailyStat 的 AvgDecodeTokS 改为 *float64(null=无有效解码样本)
// UsageSummary 新增:CacheHitRate *float64 `json:"cache_hit_rate"`、
//   DecodeSampleCount int64 `json:"decode_sample_count"`、
//   FirstRecordedAt int64 `json:"first_recorded_at"`、Completeness string `json:"completeness"`
// DailyStat 新增:CachedTokens int64 `json:"cached_tokens"`、CacheHitRate *float64、
//   Completeness string、GapCount int64
// RequestLogItem 新增:TTFTMs *float64 `json:"ttft_ms"`
// Overview 响应新增:UsageStartedAt int64 `json:"usage_started_at"`

// 新类型:
type HourlyBucket struct{ Day string; Hour int; InputTokens, OutputTokens, CachedTokens, TotalTokens, Requests, DecodeMs int64; Completeness string }
type UsageGap struct{ ID int64; Kind, InstanceID, Day string; StartTS, EndTS, AffectedEstimate int64; Note string; RecordedAt int64 }
type EngineInstanceInfo struct{ InstanceID string; EngineSince int64; Commit string; Started, FirstSeenAt, LastSeenAt int64; TotalsRequestsAtFirstSeen int64; RestartCount int }
type CollectorStatusInfo struct{ Mode, EngineURL string; Connected bool; LastPollAt, LastMetricsAt int64; LastError *string; MetricsIntervalMS, SlotsIntervalMS int }
type UsageStatusResponse struct{ /* §6.2 usage/status 全字段 */ }
```

`internal/storage` 方法(主代理实现;API 子代理按签名调用):
```go
func (db *DB) Aggregate(fromMS, toMS int64) (Aggregate, error)   // Aggregate 增 DecodeSumMS/DecodeOutputSum/DecodeSamples;方法 WeightedAvgDecodeTokS() *float64、CacheHitRate() *float64
func (db *DB) TrendBuckets(fromMS, toMS int64, granularity string) ([]model.TrendPoint, error) // hour 粒度读 usage_hourly
func (db *DB) DailyPage(from, to string, page, pageSize int, sort, order string) (model.Paged[model.DailyStat], error) // DTO 扩展后自动带 cached/hit/completeness
func (db *DB) RequestLogPage(from, to string, page, pageSize int, sort, order string) (model.Paged[model.RequestLogItem], error) // 保留
func (db *DB) RequestLogPageFiltered(from, to string, page, pageSize int, sort, order, modelFilter, statusFilter string) (model.Paged[model.RequestLogItem], error) // 新
func (db *DB) UsageHourly(fromDay, toDay string) ([]model.HourlyBucket, error) // 新,读 usage_hourly
func (db *DB) FirstRecordedAt() (int64, error)                                  // 新,MIN(started_at)*1000,无行=0
func (db *DB) RecentGaps(limit int) ([]model.UsageGap, error)                   // 新
func (db *DB) SchemaVersion() int                                               // 新
func (db *DB) RefreshUsageRollups(days []string) error                         // 新,同事务重算 daily+hourly(内核/collector 调用)
func (db *DB) RecordGap(g model.UsageGap) error                                // 新
func (db *DB) UpsertEngineInstance(inst model.EngineInstanceInfo) error        // 新
```

前端轮询口径:用量页 summary/trend 每 5s 轮询 + SSE 事件触发重拉;无新端点依赖 SSE。

---

## 7. demo/real 双模式隔离(S6)

- `demo_mode=true`:采集器=mock 引擎,所有 usage API 读 **mock.db**;Prune 只清 mock.db;**绝不写 monitor.db**。
- `demo_mode=false`(生产默认):采集器=Basalt collector,读 **monitor.db**。
- 切换经 `PUT /api/v1/settings` → `ReloadCollector` 热切换(现有机制);切换不迁移数据,两库独立。
- UI 必须在所有页面显示 demo/real 徽标(overview/usage API 已带 demo_mode 字段)。
- 验收:demo 运行 N 分钟后 monitor.db 的 request_log/daily_usage 行数与 mtime 不变(测试覆盖)。

---

## 8. 采集间隔与热调整

- `engine_interval_ms`(默认 1000,250-60000)、`slots_interval_ms`(默认 1000)已经 PUT /settings 校验持久化;**Phase 3 必须确认/实现热生效**(改间隔不重建基线——基线按计数器当前值建立,与时间无关,天然安全)。
- 现状疑点:collector Options 只传 SlotsIntervalMS,metrics 轮询间隔疑似硬编码 1s——Phase 3 打通 `engine_interval_ms` → collector ticker。
- 断线退避 1/2/5/10/15s(Phase 2 已实现,保留);退避期间不清空快照、不清零 UI。

---

## 9. 验收映射(spec §12 四十项 → 测试载体)

| 类别 | 测试文件 | 覆盖 |
|---|---|---|
| 记账规则 1-14 | internal/collector/basalt/accounting_test.go(已有)+ fakeengine_test.go | 样本回放 |
| 跨午夜归因 | storage/sqlite_test.go(新增):跨日请求归开始日、跨日刷新昨日、SSE 跨日事件 | |
| 重启恢复 | collector/basalt/abnormal_test.go(扩展):监控重启幂等、引擎重启 gap、计数器回退不回减 | |
| int64 溢出/大值 | sqlite_test.go(新增):>2^31 token、>2^31 请求数 | |
| 迁移 | sqlite_test.go(新增):v1 库升级到 v2 数据保留 | |
| 保留分批 | sqlite_test.go(新增):分批删除、延迟首跑、不删今日 | |
| 加权平均/命中率 | sqlite_test.go + handlers_test.go(新增) | |
| 筛选分页 | handlers_test.go(新增):model/status 筛选、排序、分页边界 | |
| demo 隔离 | app 级测试(新增):demo 写 mock.db 不碰 monitor.db | |
| API 一致性 I1-I5 | handlers_test.go(新增) | |
| UI 口径解释 | 前端冒烟(浏览器实测):完整性标记、统计开始时间、悬停全值、gap 明细 | |

---

## 10. 待核验项(audit-basalt,核验结果回填后本文档升级 v1.0)

- [ ] Q1 上游 lapilli tag/版本与 §2 规则逐条复核(Basalt 0.10.0 实测样本)。
- [ ] Q2 `requests[].time` 精确语义(epoch 秒、服务器启动时间基准)与 `duration_s` 缺失边界。
- [ ] Q3 `decode_time_ms` 推导公式锚定(现实现如何从 requests[] 得出;真实样本核验)。
- [ ] Q4 引擎重启后 `totals.since`/archive 合并行为实测(实例 ID 跨重启稳定性)。
- [x] Q5 `/api/totals-reset` 存在性已确认(handler.py:1211-1224,POST,需鉴权)。**严禁调用**(红线)。
- [x] Q6 已核验:**GET /api/monitor 列表模式**(monitor.py:383-390,_summary 排除 input/output/reasoning/response/tools,仅元数据+token 计数,每模型最近 100 条)是比 12 条环形缓冲更完整的合规明细来源。裁定见 §12。/api/logs SSE(2000 行内存环,带毫秒时间戳)缓议,不作为依赖。
- [ ] Q7 在途请求(in-flight)在 /metrics 的可见字段(queued/prefill/generating),用于 UI 实时状态而非累计。

## 11. 已知限制(向用户披露,spec §10)

1. 明细覆盖 = 监控启动后的环形缓冲窗口;启动前/被挤掉的请求不可恢复(本实例:943 个引擎请求中只记录了 136 个)。
2. 跨午夜请求整体归开始日(误差 ≤ 单请求时长)。
3. "引擎累计"与"监控累计"两个口径并存,UI 必须同时呈现并解释差异。
4. totals.requests 引擎重启归零,对账以进程内窗口为限。
5. 平均生成速度仅在有有效解码时段的行上有值,否则 null。

## 12. 审计回填与隐私裁定(audit-basalt 增量发现,2026-12-28)

1. **totals 归零修正**:§2-8 已修正——无 --totals-file 时引擎重启 totals 全归零;request_log 是唯一持久账本。
2. **written 语义修正**:PHASE2-CONTRACT 第 93 行"written=缓存写入"表述错误。核验 service_finish.py:106-108:**totals.written = 输出 token 累计**(与 requests[] 的 output 同源累加),不是缓存写入。缓存写入看 totals.cached(= reused 前缀命中)。
3. **/api/monitor 列表模式裁定**:可作为**可选补充明细源**——冻结为设置项 `engine.monitor_list_enabled`(**默认 false**),仅用户显式开启后轮询**列表模式**;`?id=X` 单条模式(含对话内容)**永久禁止**,任何配置下都不调用。开启后列表模式行与环形缓冲行按 id 去重合并入 request_log(status/时间/token 以监控观测为准,列表模式补 id 与元数据)。理由:100 条/模型显著缩小明细缺口且无对话内容;但契约红线历史在,必须 opt-in。
4. **/api/logs SSE**:2000 行内存环、文本解析、重启即失——不纳入 Phase 3 依赖;记录为未来 gap 回填候选。
5. **PHASE2-CONTRACT 错误登记**:第 93 行(written)与 §3-8(totals 无条件持久)两处表述以本冻结文档为准;audit-basalt 最终报告将给出 file:line 证据清单。
