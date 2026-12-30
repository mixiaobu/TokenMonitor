# Basalt 统计口径审计报告(TokenMonitor Phase 3)

- 审计角色:Agent A(audit-basalt),纯只读研究
- 审计时点:2026-12-28 15:33–16:06(Asia/Shanghai,UTC+8)
- 引擎:Basalt 0.10.0(llama.cpp 系)@ http://127.0.0.1:9091,Lapilli 服务层 0.17.0
- 模型:Qwen4-35B-A3B(NVFP4-GPTQ-DFlash2),context 1,048,576,batch_slots/max-running 3
- 约束遵守:全程仅 GET 只读;未触发任何推理;未重启/修改 Basalt;未清缓存;TokenMonitor 源码零改动;monitor.db 仅以只读方式分析(备份副本);本报告未写入任何用户提示词/回答内容(所有样本均为纯数值元数据)。

---

## 0. 执行摘要(mystery 破解)

**前端「今日 Token」= 8,926,807(2026-12-28 验证)的确切来源已定位:**

- 它是 **monitor.db `request_log` 表在观测时点(≈15:16:2x)的「今日」聚合值**,不是引擎生命周期累计值。
- 精确匹配:对备份库 136 行按 `id` 序做前缀和,在 **r_0916**(started_at = 2026-12-28 15:16:22.817)处累计 **恰好等于 8,926,807**(分毫不差)。即该数值 = 已提交的 r_0778…r_0916(扣除缺失块 840–869)共 **109 行**的 `Σ total_tokens`。
- 计算公式(代码实锤):`collector.Today()` → `storage.TodayBounds(now)`(本地当日 [00:00, 次日 00:00))→ `db.Aggregate(from,to)` → `Σ request_log.total_tokens`,其中 `total_tokens = input_tokens + output_tokens`(**cached 不重复加**)。
- **它统计的确实是「今日」(按 started_at 归属),没有把引擎累计当成今日值**——这一行为是正确的(采集器红线:引擎累计永不写入今日)。
- **但 DB 本身严重低计**:引擎自启动(11:17:47)至 15:59:22 已完成 **1056** 个请求,DB 仅观测到 **248 行(23.5%)**。缺失 808 = **777 条监控启动前**(r_0001…r_0777,11:17→14:34,永久不可得)+ **30 条连续环形缓冲驱逐**(r_0840…r_0869)+ 1 条快照竞态(r_1056)。Token 维度:引擎累计 prompt+written = **84,532,354** vs DB 今日 total = **20,463,996(24.2%)**。

**一句话结论:8,926,807 是一个「正确口径但不完整」的今日值——算式正确(今日、input+output、cached 不重复),但分母(观测到的请求集)因环形缓冲丢失与监控前窗口而系统性偏低。Phase 3 冻结 schema 时,核心矛盾不是「算错」,而是「明细不完整 + 引擎累计不可持久」。**

---

## 1. 审计范围与方法

| 步骤 | 方法 | 产物 |
|---|---|---|
| 端点实测 | GET /metrics(两次,间隔 5.4s)、/metrics?format=prometheus、/slots、/props、/v1/models、/v1/status、/health、/api/monitor | 附录 A/B 样本 |
| 源码核验 | lapilli 上游(github.com/chris83-dev/lapilli-v100)+ 本地安装源码(service_finish.py / service.py / service_core.py / service_status.py / handler.py / monitor.py / process.py) | §3/§4/§10 file:line 证据 |
| 采集器追踪 | internal/collector/basalt/collector.go、metrics/{counter,requests,engine}.go、internal/storage/sqlite.go、internal/api/handlers.go | §6 |
| DB 只读审计 | 备份 monitor-preaudit.db + 活 monitor.db(mode=ro),python sqlite3 | §7 |
| 契约核验 | docs/PHASE2-CONTRACT.md §2/§3/§9 逐条对照实测与源码 | §10 |

引擎进程取证:`Get-NetTCPConnection -LocalPort 9091` → PID 67500(python.exe,uv cpython-3.14),`Get-Process` → Start = 2026-12-28 11:17:47;完整命令行确认 **无 `--totals-file`、无 `--config`**(关键:决定 totals 重启归零,见 §3)。

---

## 2. 问题 1:引擎统计端点清单

实测可用端点(全部 GET 只读):

| 端点 | 形态 | 用途 | 备注 |
|---|---|---|---|
| `/metrics` | JSON,**23 个顶层键** | 统计主源 | 键:engine, live, requests, best, gaps, started, totals, conversation, experts_map, experts_live, experts, hardware, hardware_static, history, models, swap, startup, images, models_rev, update, voice, conversations, galerie |
| `/metrics?format=prometheus` | 文本 `basalt_*` 家族 | 对账/外部监控 | **只导出非零序列**(实测 error/length 未出现) |
| `/slots` | JSON,3 槽 | 活动槽位快照 | **空闲槽残留上一请求字段**(§4/§9.3) |
| `/props` | JSON | 引擎属性 | basalt={version:0.10.0, capabilities:[answer_now,logprobs,documents]} |
| `/v1/models` | JSON,data+models 双数组 | 模型列表 | id=Qwen4-35B-A3B |
| `/v1/status` | JSON | 服务/活动/时延/机器 | **activity.requests = totals.requests + busy**(实锤) |
| `/health` | JSON | 健康 | api_key:false(无鉴权) |
| `/api/monitor` | JSON,列表模式 | **可选补充明细源**(opt-in) | 每模型最近 100 条,无对话内容;`?id=X` 单条模式**永久禁止**(含对话内容) |
| `/api/logs` | SSE | 文本日志流 | 2000 行环、文本解析、重启即失——**缓议**,仅记录(§5) |
| `/dashboard` | HTML | Basalt 控制台 | 非结构化,不作采集源 |

**关键观察:引擎不提供任何持久化的请求级事件存储。** 所有明细都来自内存态(`requests[]` 12 条环 / `/api/monitor` 100 条环 / `/api/logs` 2000 行环),server 重启即失。唯一持久账本是 TokenMonitor 自己的 monitor.db `request_log`。

---

## 3. 问题 2:累计 token 计数器语义

### 3.1 哪个端点/字段提供累计计数

`/metrics` 的 **`totals`** 节(进程级累计,自 `since` 起):

```
totals = {
  since: 1798427870,          // 累计起点 epoch 秒
  requests: 1056,             // 累计完成请求数
  prompt: 82728133,           // 累计 input(含 cached)
  reused: 77175365,           // 累计 cached(⊆ prompt)
  written: 1804221,           // 累计 output(含已接受草稿,不含被拒草稿)
  prompt_ms: 2223940.699999999,
  decode_ms: 26809394.299999997,
  cost_*_per_million: 0, cost_usd: 0.0   // 未配置计价
}
```

`/metrics` 的 **`requests[]`** 节提供**请求级**明细(最近 12 条,新在前,id `r_NNNN`)。

### 3.2 是否单调递增 / 何时开始累计 / 重启行为

- **单调递增(进程内)**:是的。两次 /metrics 采样间隔 5.4s(15:59:22.645 → 15:59:28.037),窗口内无请求完成 → **totals 完全不变**;同期 `live.generated` 2716→3147(+431)、`live.tok_s` 212.1→170.6、`kv.used_tokens` 160,179→160,925 连续变化。**实锤:totals 仅在请求完成时阶跃,live 字段逐 token 连续。**
- **累计起点**:`totals.since` = 服务进程启动时间(本例 `since == started == 1798427870`,对应 2026-12-28 11:17:47 本地)。引擎子进程(basalt.exe)另起于 `gaps.engine_start = 1798427904.82403`(server 起后 +34.8s,模型加载耗时)。
- **重启是否归零**:**是,在无存档部署下全部归零。** 取证:全盘搜索 `*.totals.json`(ai 目录 + AppData\Roaming\TokenMonitor)**零命中**;进程命令行**无 `--totals-file` / `--config`。机制:lapilli 仅在配置 totals 存档时把 prompt/reused/written 经 per-model archive 跨重启保留(`service_core.py:514-531` 每请求完成原子写盘);**`requests_done` 永不持久化**(`service_core.py:445`),server 重启后 `requests[]` id 从 r_0001 重来。`POST /api/totals-reset` 存在(`handler.py:1211-1224`:改名 .prev.json + 五项清零 + requests_done=0)——**本次审计未调用**(红线)。
- **引擎实例/重启识别**:三重重启检测(`engine.go:87-160` OnMetrics):① `doc.Started` 变化 → serverRestart;② `gaps.engine_start` 变化 → 引擎进程重启;③ `totals.since` 变化 → instanceChanged。实例 ID = `composeInstanceID()` = `"<since>-<commit>-<started>"`(`engine.go:293-307`),本例 = **`1798427870-1c40dc310a-1798427870`**(started 段必填,防跨 server 重启行覆盖)。`/v1/status` 的 `activity.requests`(=1057)= `totals.requests`(1056)+ busy(1),公式实锤。

### 3.3 计数器代次/时间戳

- 引擎**不提供**计数器代次(generation/epoch)字段。识别重启靠 `started`/`since`/`gaps.engine_start` 三个时间戳的变化。
- `requests[]` 每条带 `time`(起始 epoch 秒,float),**无完成时间戳**(仅 `duration_s`,0.1s 精度)。
- `/api/monitor` 每条带 `started_at`/`finished_at`(float epoch 秒,微秒精度)——是带完成时间戳的最完整明细源(但内存态、100 条/模型)。

---

## 4. 问题 3:字段语义映射

### 4.1 input_tokens 是否已包含 cached 部分?——**是,四处独立证据**

| 证据 | 数值 | 来源 |
|---|---|---|
| requests[] 样本 r_1056 | prompt_tokens=100,287,reused=100,190(命中 99.9%) | /metrics |
| last_timings | prompt_n(97,新读)+ cache_n(100,190,reused)= prompt_tokens(100,287) | /v1/status |
| prometheus | `basalt_prefix_cache_query_tokens_total`(84,262,981)**精确等于** `basalt_prompt_tokens_total`(84,262,981) | /metrics?format=prometheus |
| 采集器派生 | `PrefillTokens = clamp(PromptTokens − ReusedTokens, 0)` | requests.go:99-143 |

→ **cached_tokens 是 input_tokens 的真子集**;prefill(实际计算的新读)= input − cached。

### 4.2 prefill 是独立计数还是 input−cached?——**派生值,非引擎独立计数器**

引擎不直接暴露「prefill tokens」累计字段。`requests[].prompt_ms` 仅覆盖**新读部分**(实测 r_1056:97 新读 / 4.4ms = 22,045 tok/s,与 `last_timings.prompt_per_second=22,045.5` 吻合)。采集器用 `clamp(prompt − reused, 0)` 派生 prefill_tokens 存入 DB(request_log.prefill_tokens),这是**派生列**,非引擎原生。

### 4.3 MTP/草稿 token 是否有计入输出的风险?——**无;written 仅含已接受草稿**

- 机制:`written` = 输出 token 累计(`service_finish.py:106-108`,lead 已确认 m00176 第 4 点)。草稿投机解码(dflash2,spec=8)下,**仅被接受的草稿 token 计入输出,被拒绝的不计**。
- 实测:requests[] r_1056 drafts_offered=1014 > drafts_accepted=911;output_tokens=1441=`last_timings.predicted_n`;draft_len=output/decode_windows(1441/530=2.72)。prometheus:`basalt_draft_tokens_total`=1,063,693(offered)、`basalt_draft_tokens_accepted_total`=767,524(接受率 72.2%)——两者均**不**进入 written/prompt 记账。
- 多 pass 请求:decode_ms/generated 取全 pass 累计(`service_finish.py:40-47` `_counted_last/_timed_last`,passes>1 时 :61-62)。

### 4.4 OpenAI 与 Anthropic 协议是否计入同一组计数器?——**是,全部 5 个推理端点共用**

- `handler_chat.py:31` 注释明示「behind /v1/chat/completions, /v1/responses and /v1/messages」;:93 /v1/responses、:107 `self.svc.run(...)`。
- `api/openai.py:104` svc.run;`api/anthropic.py:56` svc.run;三者都进 `service.py` 主漏斗(finally → `_settle_request` → `_finish_request`)。
- `/v1/completions`(raw)走 `handler_raw` → `service_raw.py:233` 直接 `_finish_request`。
- → **OpenAI / Anthropic / Responses / raw completions 全部计入同一组 totals 计数器。**

### 4.5 finish 词表与结算漏斗(取消/失败/断开是否记账)

- 引擎 DONE 行 finish 词表:**{stop, length, cancel, error, room}**。
- 服务层映射:`room`→error(KV_GROW_ERR,`service.py:448-452`);QUIT 短停→error(`service.py:576-578`);**客户端断开→disconnect**(GeneratorExit,`service.py:579-581`)。
- `service.py:582-590` finally 块**无条件**调 `_settle_request(st,…,finish=finish)` → 取消/错误/断开都记账。
- **但** `service_finish.py:49-86` `_settle_request`:**仅 `st["busy"]=True`(已进引擎生成)才调 `_finish_request`**(:57,:63);`busy=False`(引擎前失败,如 4xx/解析错)**不记账**。→ **引擎前失败的请求在 totals/requests[] 中不可见**(§10 存疑项)。
- prometheus 实测:`basalt_requests_finished_total{finished_reason=stop}`=1069、`{cancel}`=2、**`{disconnect}`=3**(error/length 序列未出现→零计数不导出或确为零)。

---

## 5. 问题 4:请求级明细来源

| 来源 | 容量 | 时间戳 | 内容 | 持久性 | 可靠性结论 |
|---|---|---|---|---|---|
| `/metrics` requests[] | **12 条环**(新在前,r_NNNN) | 仅 started(`time`),无完成时间 | 纯元数据(prompt/reused/output/finish/drafts/timings) | 内存,server 重启即失 | **一个采集间隔内完成 >12 条 → 旧条目永久丢失**(实测丢失 30 连续条) |
| `/api/monitor` 列表模式 | **100 条/模型** | started_at + **finished_at**(float 微秒) | 纯元数据(*_truncated 布尔,**无对话内容**) | 内存,重启即失 | 比 12 条环好得多,但 id 空间不同(uuid4 hex[:12] ≠ r_NNNN),**无法直接对账**,只能按 started_at 模糊匹配 |
| `/api/logs` SSE | 2000 行环 | 每行 t(epoch float ms) | 文本日志(含 done_line 完成事件) | 内存,重启即失 | 文本解析脆弱,**缓议**(lead 裁定 m00176 第 2 点),仅作未来 gap 回填候选 |
| `/slots` | 3 槽(瞬时) | 无历史 | 活动槽位快照 | 瞬时 | 仅反映活动槽位,**历史请求不在此**;空闲槽残留上一请求字段(§9.3) |

**明确结论:明细不可完整获取。** 引擎不提供持久化请求事件存储。三条明细源全是内存环,且容量/精度各异、id 空间互不连通。覆盖小于轮询间隔的短请求、并发槽位快速复用、取消/失败请求的完整明细,**无法从引擎侧保证**。唯一持久、可对账的明细账本是 TokenMonitor 自己的 monitor.db `request_log`——但它只能记录「被观测到」的请求,环形丢失与监控前窗口永久缺失(§7/附录 C)。

**lead 裁定纳入(m00176 第 1 点):`/api/monitor` 列表模式冻结为设置项 `engine.monitor_list_enabled`(默认 false),仅用户显式开启后轮询列表模式;`?id=X` 单条模式永久禁止(任何配置下都不调用)。** 列表模式精确 JSON 形状见附录 B。

---

## 6. 问题 5:TokenMonitor 采集器 8,926,807 公式追踪

### 6.1 调用链(全部 file:line)

```
internal/api/handlers.go:96-122  overview
  └─ today = h.activeDB().Aggregate(storage.TodayBounds(time.Now()))
       ├─ storage.TodayBounds(now)            sqlite.go:618-621
       │    └─ dayRangeMS(now)                sqlite.go:605-612
       │         = 本地 YYYY-MM-DD → [当日00:00, 次日00:00) 毫秒区间
       └─ db.Aggregate(fromMS, toMS)          sqlite.go:344-350
            └─ rowsBetween → sumRows:
                 ΣInputTokens / ΣOutputTokens / ΣCachedTokens / ΣTotalTokens
                 / RequestCount++ / decodeSum(仅非 nil)

internal/collector/basalt/collector.go:406-427  Today()
  └─ 同样 TodayBounds → db.Aggregate → TodayStats{
        TotalTokens = agg.TotalTokens,
        InputTokens, OutputTokens, CachedTokens,
        RequestCount, AvgDecodeTokS }
```

`collector.Today()` 与 `handlers.overview` 同源同值(契约 §3.2/§3.4:usage/summary、usage/trend、overview.today 共用单一聚合源)。

### 6.2 total_tokens 算式(cached 是否重复加?)

`internal/collector/basalt/metrics/requests.go:99-143` `buildRequestRow`:

```
TotalTokens = InputTokens + OutputTokens      // requests.go:136
```

- `InputTokens = e.PromptTokens`(= requests[].prompt_tokens,**含 cached**)
- `OutputTokens = e.OutputTokens`(= requests[].output_tokens)
- `CachedTokens = e.Reused`(= requests[].reused,**单独展示,不并入 total**)
- `PrefillTokens = clamp(PromptTokens − ReusedTokens, 0)`(派生)

→ **total_tokens = input + output;input 已含 cached,cached 不再加。算式正确,无重复加。**

### 6.3 它统计的是「今日」还是「引擎启动以来全部」?

**是「今日」(按 started_at 归属),不是引擎累计。** 采集器红线(`collector.go:11-12, :402-405`):引擎累计(totals)**永不**写入今日;今日值完全来自 monitor.db `request_log` 按 `started_at ∈ [今日00:00, 次日00:00)` 聚合。`Aggregate` 出错或 db=nil → 返回零值 + 日志(不回退到引擎累计)。

→ **采集器没有把引擎生命周期累计值当成今日值。8,926,807 是真实的「今日已观测请求」聚合值。**

### 6.4 那为什么数字偏低?——完整性问题,不是口径问题

8,926,807 偏低的原因不在算式,而在**观测集不完整**:

1. **监控前窗口(777 条)**:引擎 11:17:47 启动,采集器 ≈14:34 才开始轮询。r_0001…r_0777 在监控启动前完成,永久不在 DB。首连**不得**从引擎累计回填(用户红线)——DB 中 2026-12-27 的 daily_usage 为零值 seed 行,无引擎累计 seeding,红线被遵守。
2. **环形缓冲驱逐(30 条)**:r_0840…r_0869 连续 30 条缺失。原因不可分解(单间隔突发 >12 完成,或采集器离线窗),两者皆永久丢失。`engine.go:151-157` 的 `LostRequests` **只记录丢失、永不伪造行**,但**仅测试引用,未暴露到 UI/DB/Snapshot**(Phase 3 建议接入 gap 记录)。
3. **快照竞态(1 条)**:r_1056 在 DB 读取与 /metrics 抓取之间完成。

→ **8,926,807 是「正确口径但不完整」的今日值。Phase 3 的真正挑战是明细完整性(环形丢失 + 监控前窗口),而非统计口径错误。**

---

## 7. 问题 6:monitor.db 只读审计

### 7.1 表结构(sqlite.go:64-92)

```sql
CREATE TABLE daily_usage (
  date TEXT PRIMARY KEY,
  input_tokens INTEGER, output_tokens INTEGER, cached_tokens INTEGER,
  total_tokens INTEGER, requests INTEGER, avg_decode_tok_s REAL
);
CREATE TABLE request_log (
  id TEXT PRIMARY KEY,
  engine_instance_id TEXT, model TEXT,
  started_at INTEGER,        -- 毫秒 epoch
  ended_at INTEGER,
  status TEXT,
  input_tokens INTEGER, output_tokens INTEGER, cached_tokens INTEGER,
  prefill_tokens INTEGER,    -- 派生列(契约 §3.3:不持久化为真值)
  total_tokens INTEGER,
  duration_ms INTEGER, decode_tok_s REAL,
  finish_reason TEXT
);
CREATE INDEX idx_request_log_started  ON request_log(started_at);
CREATE INDEX idx_request_log_instance ON request_log(engine_instance_id);
-- WAL + busy_timeout=5000(sqlite.go:43-49)
```

写入:`InsertRequests` = `INSERT OR REPLACE` 单事务(sqlite.go:131-158)。`RequestLogRow.PrefillTokens` 为 `*int64` 派生字段。

### 7.2 是否已持久化真实 token 数据 / 历史数据

**是,已持久化真实数据(单实例,今日)。** 审计了两个副本:

| 副本 | 时点 | request_log 行数 | id 范围 | 今日 Σ total | daily_usage |
|---|---|---|---|---|---|
| monitor-preaudit.db(备份) | 15:33 | 136 | r_0778…r_0943(缺 840-869) | **11,952,391**(input 11,741,538 + output 210,853;cached 11,377,472;prefill 364,066) | 2 行:2026-12-27 全零 seed + 2026-12-28 与聚合精确一致 |
| monitor.db(活库) | 15:59 | 248 | r_0778…r_1055(缺 840-869) | **20,463,996**(input 20,036,601 + output 427,395;cached 18,869,350;prefill 1,167,251) | 2026-12-28 行与聚合精确一致(requests=248,avg=89.2) |

- 全部行:`status=completed`,`finish_reason=stop`,单实例 `1798427870-1c40dc310a-1798427870`。**无 canceled/error/disconnect 行**(mapFinish 的 disconnect 误分类尚未在数据中触发,是潜在缺陷,§10)。
- `daily_usage` = `request_log` 聚合 by construction(`DailyAggregate(date)` = dayRangeMS → Aggregate,sqlite.go:372-378;契约 §3.1)。2026-12-27 为零值 seed 行(应用启动时 upsert,容忍零请求日)。
- **备份非同一时点快照**:备份 REST overview(137 条 / 12,004,577)与备份 DB dump(136 行 / 11,952,391)差 1 条 / 52,186 token——两个备份产物抓取时点不同(REST 晚于 DB dump,或末条提交在两者之间)。**两个副本内部各自一致**;审计/报告须注明此时序错位。

### 7.3 历史数据覆盖

仅 2026-12-28 单日、单引擎实例、监控启动后(14:34 起)的观测。无跨日历史、无多实例历史。`TrendBuckets`(sqlite.go:396-439)按本地时区小时/日分桶、空桶补零,但当前数据不足以验证跨日趋势。

---

## 8. 问题 7:建议统计口径表(供主代理冻结)

> **total_tokens 公式(冻结红线):`total_tokens = input_tokens + output_tokens`;`input_tokens` 已含 `cached_tokens`,`cached_tokens` 不得再加。** 等价:`total_tokens = (prefill_tokens + cached_tokens) + output_tokens`。**绝不可**用 `totals.prompt + totals.reused`(那会把 cached 重复加)。

| 口径字段 | 精确定义 | 数据来源(引擎字段 → DB 列) | 是否可靠 | 已知限制 |
|---|---|---|---|---|
| **input_tokens** | 单完成请求的 prompt 总 token,**含**前缀缓存命中部分 | `requests[].prompt_tokens` → `request_log.input_tokens`;进程对账:`totals.prompt` | 高(进程内) | 引擎重启(无存档)归零;单间隔 >12 完成则环形丢失 |
| **output_tokens** | 单完成请求生成 token,**含已接受草稿、不含被拒草稿** | `requests[].output_tokens` → `request_log.output_tokens`;进程对账:`totals.written` | 高 | 多 pass 请求取全 pass 累计(service_finish.py:40-47) |
| **cached_tokens** | 前缀缓存命中 token,**⊆ input_tokens** | `requests[].reused` → `request_log.cached_tokens`;进程对账:`totals.reused` | 高 | 依赖 `--prompt-cache` 配置;缓存禁用时为 null |
| **prefill_tokens** | 实际需计算的新读 prompt token = input − cached(**派生值**) | `clamp(prompt_tokens − reused, 0)` → `request_log.prefill_tokens` | 派生,可靠 | 非引擎原生计数器;负值 clamp 为 0 |
| **total_tokens** | **input_tokens + output_tokens**(cached 已含于 input,**不再加**) | 逐行 Σ;进程对账:`totals.prompt + totals.written` | 高 | 见上方冻结红线 |
| **request_count** | 聚合窗口内完成请求数 | `COUNT(request_log WHERE started_at∈window)`;进程对账:`totals.requests` | DB 高 / 进程高 | `totals.requests` 进程作用域;DB 计数是持久账本 |
| **completed** | finish_reason ∈ {stop, length} → status=completed | `requests[].finish` → `request_log.status` | 高 | **disconnect 当前被误归 completed**(mapFinish default 分支,requests.go:149-163) |
| **cancelled** | finish_reason ∈ {cancel, cancelled, aborted, interrupted} → status=interrupted | `requests[].finish` | 高 | 引擎 cancel 词表仅 {cancel};服务层 QUIT 短停 → error |
| **failed** | finish_reason ∈ {error, failed, failure} → status=failed | `requests[].finish` | 高 | **引擎前失败(busy=False,如 4xx/解析错)引擎不记账**,DB 无法观测 |
| **disconnect(建议新增)** | 客户端断开 → 应独立 status(而非并入 completed) | `requests[].finish="disconnect"` | **潜在缺陷** | mapFinish default→completed 是缺陷;Phase 3 应显式映射 disconnect → cancelled/interrupted |

**可靠性总评**:进程内(totals/requests[])字段语义清晰、可靠;**持久层(monitor.db)是唯一可对账账本,但完整性受环形缓冲与监控前窗口限制**。avg_decode_tok_s = 逐请求 decode_tok_s 的简单平均(仅非 nil),**非按 token 加权**——口径表须注明。

---

## 9. 问题 8:跨天归属

### 9.1 引擎计数器的时间归属精度

- `requests[].time` = **起始 epoch 秒**(float,UTC epoch,无时区信息)。起始时间归属精度到秒。
- `requests[]` **无完成时间戳**,仅 `duration_s`(0.1s 精度)→ 完成时间 = time + duration_s 为**近似**。
- `/api/monitor` 有 `started_at`/`finished_at`(float epoch 秒,微秒精度)——**完成时间归属的精确来源**(但内存态、100 条)。
- `/api/logs` 每行带 `t`(epoch float ms),含 done_line 完成事件——完成时间来源(但文本解析、2000 行环)。

### 9.2 两次采样之间跨午夜能否准确拆分?

**按 started_at 拆分:精确。** TokenMonitor 当前设计按 `started_at` 归属(`requests.go:111-115`:`StartedAt = Time×1000`,`EndedAt = StartedAt + DurationS×1000`;daily 分桶按 started_at)。一个 23:59:50 开始、00:00:30 完成的请求,**整体归属开始日(前一日)**。这是设计选择:对 started_at 精确,对「完成时间口径」可能不符直觉。

**按完成时间拆分:引擎侧不精确。** requests[] 无完成时间戳;若要用完成时间做跨天拆分,只能靠 `/api/monitor` 的 `finished_at`(微秒精度)或 `/api/logs` 的 done_line 时间戳——两者皆内存态、非持久。

### 9.3 引擎是否提供带时间戳的事件?

- **起始时间戳**:有(requests[].time / /api/monitor started_at)。
- **完成时间戳**:requests[] 无(仅 duration_s);/api/monitor 有(finished_at);/api/logs 有(行 t)。
- **无带时间戳的持久化事件流**。跨天归属的精度上限 = 起始时间戳精度(秒级,足够);完成时间归属精度依赖非持久源。

**建议**:Phase 3 冻结口径时明确「跨天归属以 started_at 为准」,并在文档注明「跨午夜请求整体计入开始日」;若未来需要完成时间口径,须依赖 /api/monitor(opt-in)或自建落盘,引擎侧无持久保证。

---

## 10. PHASE2-CONTRACT 核验结果:确认 / 推翻 / 存疑

> 按 lead 指令(m00176 第 5 点)单列。推翻项带 file:line 证据。

### 10.1 确认(契约表述与实测/源码一致)

| # | 契约条款 | 核验证据 | 结论 |
|---|---|---|---|
| C1 | §2「/metrics 23 顶层键」 | 实测枚举 23 键(§2 表) | ✅ 确认 |
| C2 | §2 totals.since 语义;无存档重启归零 | 全盘无 *.totals.json;命令行无 --totals-file/--config;service_core.py:514-531(存档写盘)、:445(requests_done 不持久) | ✅ 确认 |
| C3 | §2 requests_done 重启 → requests[] id 从 r_0001 重来 | service_core.py:445 | ✅ 确认 |
| C4 | §2 requests[] 12 条环 + r_NNNN 每进程单调 | 实测 12 条新在前;r_NNNN 实例内单调 | ✅ 确认 |
| C5 | §3 prompt_tokens ⊇ reused | 四处证据(§4.1 表) | ✅ 确认 |
| C6 | §3 output_tokens 不含未接受 MTP 草稿 | service_finish.py:106-108;drafts_accepted<offered;predicted_n=output | ✅ 确认 |
| C7 | §9 /slots 空闲槽残留上一请求字段 | 实测槽0 idle 残留 r_1056 的 ctx_used/drafts_*/accept_pos;service_status.py:163-193 | ✅ 确认 |
| C8 | §2 activity.requests = totals.requests + busy | /v1/status 1057 = 1056 + 1 | ✅ 确认 |
| C9 | §3 五推理端点共用同一组计数器 | handler_chat.py:31,:93,:107;api/openai.py:104;api/anthropic.py:56;service_raw.py:233 | ✅ 确认 |
| C10 | §3 live.tok_s = 引擎 2s 窗聚合(采集器最高优先源) | engine.go:365-439 updateLiveLocked;实测 live.tok_s 连续变化 | ✅ 确认 |
| C11 | §3 finish 词表 + 服务层映射 | 引擎 {stop,length,cancel,error,room};service.py:448-452(room→error)、:576-578(QUIT→error)、:579-581(disconnect) | ✅ 确认 |
| C12 | §3 _settle_request 仅 busy=True 记账 | service_finish.py:49-86,:57,:63 | ✅ 确认 |

### 10.2 推翻(契约表述错误)

| # | 契约条款 | 推翻证据 | 结论 |
|---|---|---|---|
| **O1** | **§3 第 93 行:「written = 缓存写入(独立量,不属于输入口径)」** | **written = 输出 token 累计**,非缓存写入。证据:`service_finish.py:106-108`(written += n,n=output/generated token);契约自身 §3-1/§3-2 亦表述「written=output/generated 计数」,与第 93 行**自相矛盾**。lead 已确认(m00176 第 4 点):以 service_finish.py:106-108 为准。 | ❌ **推翻**(契约第 93 行表述错误,应在冻结文档修正) |

### 10.3 存疑(契约表述有条件成立 / 采集器潜在缺陷 / 口径不明)

| # | 条款/现象 | 说明 | 证据 | 建议 |
|---|---|---|---|---|
| Q1 | engine.go:100-103 与 :268-271 注释声称「prompt/reused/written 经 per-model archive 保留、since/commit 跨 server 重启保留」 | **仅当配置 totals 存档(--totals-file/--config)成立**;当前部署无存档 → 重启全归零。机制仍安全(started 段移动 → 新锚点 → 行不冲突;reset-tolerant diff 吸收归零),但注释有误导。 | 全盘无 *.totals.json;命令行无存档参数 | 冻结文档修正注释:存档保留是**条件性**的 |
| Q2 | gaps.decode_tokens=1,811,368 vs totals.written=1,804,221(差 7,147) | gaps 内部计数口径与 totals.written 不同(疑含被拒草稿/不同窗口)。**记账以 totals.written 为准。** | /metrics gaps 节实测 | 冻结文档注明两者口径差异,gaps.decode_tokens 不用于 token 记账 |
| Q3 | mapFinish default→completed(requests.go:149-163) | **disconnect 被误归 completed**。当前 DB 248 行全 stop 未触发,但引擎层已有 disconnect=3(prometheus)。**潜在缺陷。** | requests.go:149-163;prometheus finished_reason=disconnect:3 | Phase 3 显式映射 disconnect → cancelled/interrupted |
| Q4 | 引擎前失败(busy=False)不记账 | 4xx/解析错等引擎前失败,`_settle_request` 不调 `_finish_request`(service_finish.py:57,:63)→ totals/requests[]/DB **均不可见**。 | service_finish.py:49-86 | 冻结文档注明「failed 仅覆盖引擎内失败,引擎前失败不可观测」 |
| Q5 | hit_rate/pcie_share/ssd_share = null;gaps.enabled=false | 本部署降级面实测存在(§3-17 降级)。requests[] 这些字段为 null。 | /metrics 实测 | schema 须容忍这些字段为 nullable |
| Q6 | /api/monitor model 字段 = 内部适配器名 | 实测 model="qwen4-35b-a3b-ud-q8_k_xl" ≠ /v1/models 的 "Qwen4-35B-A3B"。 | /api/monitor 实测 | 采集器适配须做名称映射,勿直接当模型 id |
| Q7 | /api/monitor id 空间 ≠ requests[] id 空间 | uuid4 hex[:12](monitor.py:135-159) vs r_NNNN。**无法直接对账**,只能 started_at 模糊匹配。 | monitor.py:135-159 | 若启用 monitor_list_enabled,对账逻辑须按时间窗匹配,勿按 id |

---

## 11. 主代理冻结 schema 前必须知道的坑

1. **引擎 totals 是进程作用域、无存档重启全归零** → **monitor.db request_log 是唯一持久账本;引擎 totals 仅用于进程内对账**。冻结文档 §2-8 须如此修正(lead m00176 第 3 点已确认方向)。
2. **环形丢失是永久性的**:单采集间隔完成 >12 条 → 旧条目永久丢失(实测连续丢 30 条)。`LostRequests`(engine.go:151-157)只记录不伪造、不持久化、不暴露——**Phase 3 应把丢失计数接入 gap 记录/告警**,否则静默低计。
3. **监控前窗口不可恢复**:首连**绝不可**从引擎累计回填今日(用户红线)。当前 DB 遵守(2026-12-27 零值 seed),schema 须保持此约束。
4. **total_tokens = input + output;cached 是 input 子集,不得重复加**(requests.go:136 已正确)。冻结红线见 §8。
5. **prefill 是派生值(input − cached),非引擎计数器**;schema 须注明派生列性质,负值 clamp。
6. **disconnect 误分类是潜在缺陷**(mapFinish default→completed,requests.go:149-163)。Phase 3 冻结前**必须**决定 disconnect 的归属(建议 → cancelled/interrupted),否则取消统计失真。
7. **引擎前失败(busy=False)不可观测**(service_finish.py:57,:63)。failed 口径只覆盖引擎内失败;schema 文档须注明此盲区。
8. **requests[] 无 model 字段**:采集器从 engine.model 推断(单模型部署);多模型场景有风险,须注明。
9. **requests[] 无完成时间戳**:EndedAt = StartedAt + DurationS×1000 是近似(0.1s 取整)。跨天归属按 started_at 精确;完成时间口径依赖非持久源(§9)。
10. **/api/monitor 与 requests[] id 空间不连通**(uuid4 vs r_NNNN):若启用 monitor_list_enabled(opt-in),对账须按时间窗模糊匹配,勿按 id。
11. **/api/monitor model = 内部适配器名**(qwen4-35b-a3b-ud-q8_k_xl ≠ Qwen4-35B-A3B):须名称映射。
12. **备份产物非同一时点快照**(REST 137/12,004,577 vs DB 136/11,952,391):审计/报告须注明时序错位,勿当作矛盾。
13. **daily_usage 存在零值 seed 行**(无请求日):schema 须容忍零行;DailyAggregate by construction = request_log 聚合。
14. **gaps.enabled=false 部署下 hit_rate/pcie_share/ssd_share 为 null**:schema 须 nullable。
15. **INSERT OR REPLACE 幂等**:同 id 重观测(采集器重启同实例)替换行,ended_at/decode_tok_s 可能被精化——这是正确的,但 schema 文档须说明「行可被后续观测精化」。
16. **avg_decode_tok_s 是逐请求简单平均(仅非 nil),非按 token 加权**:口径表须注明,避免误读为吞吐加权均值。
17. **gaps.decode_tokens ≠ totals.written**(差 7,147,口径不同):token 记账**只用 totals.written / requests[].output_tokens**,gaps.decode_tokens 仅作引擎内部健康指标。
18. **契约 §3 第 93 行「written=缓存写入」是错误表述**(O1),冻结文档必须修正为「written=输出 token 累计」。

---

## 12. 附录 A:引擎端点脱敏样本

> 所有样本均为纯数值/元数据,**不含任何用户提示词或回答内容**。

### A.1 /metrics totals(15:59:22.645 与 15:59:28.037 两次,间隔 5.4s)

两次 totals **完全不变**(窗口内无完成)→ 实锤「totals 仅完成时阶跃」:

```
样本1/2 totals = {
  since: 1798427870, requests: 1056,
  prompt: 82728133, reused: 77175365, written: 1804221,
  prompt_ms: 2223940.699999999, decode_ms: 26809394.299999997,
  cost_input_per_million: 0, cost_output_per_million: 0,
  cost_cache_write_per_million: 0, cost_cache_hit_per_million: 0, cost_usd: 0.0
}
```

同期 live 变化(实锤「live 逐 token 连续」):

```
样本1 live = {state:"generating", prompt_tokens:75258, generated:2716, elapsed_s:36.0,
  tok_s:212.1, prefill_tok_s_mean:3712.2, queued:0,
  slots:{total:3,active:2,queue_depth:0}, kv:{used_tokens:160179}, preempted:0}
样本2 live = {generated:3147(+431/5.4s), elapsed_s:41.3, tok_s:170.6,
  prefill_tok_s_mean:3600.8, kv:{used_tokens:160925}}
```

### A.2 /metrics engine 节(样本1,全)

```
{model:"Qwen4-35B-A3B", max_context:1048576, version:"0.10.0",
 expert_tiers_total:"main/10240/17282,peer/0/0,ram/0/0,file/0/0",
 expert_layers:40, experts_per_layer:256, logit_bias:248320, context:1048576,
 spec:8, mtp_max:8, lookup:3, batch_slots:3, slot_cache:1, slot0_solo:1,
 continuous:1, slot_bias:1, engine:"0.10.0", lora:0, vmm:0,
 eos_ids:"248044,248046", text_prompt:1, console_stats:1, commit:"1c40dc310a",
 quant:"NVFP4", gpus:"0000:3B:00.0", kv:"int8", kv_resident:131072,
 expert_slots:10240, expert_cache_mib:17282, vram_free_mib:3003, cvec:0,
 arena_mib:7076, pool_workers:47, pcie_frac:"0.34",
 conversation_cache_mib:98304, conversation_cache_slots:64,
 tail_role_token:-1, vram_elastic:0, ram_experts_mib:7076, media_cache:1,
 batch_slots_asked:3, batch_slots_granted:3, running:2, preempted:0,
 preemptions:0, preempted_slots:"-", lapilli:"0.17.0", spill:null,
 expert_total:10240, gpu_indices:[0]}
```

### A.3 /metrics gaps 节(样本1)

```
{v:1, enabled:false, bar_ms:50.0,
 counts:{window_gpu:8453, cpu_offload:0, kv:0, emit:0, idle:0, command:1910, other:12},
 gap_max_ms:10772.3,
 last:[8 条 {slot, card:null, t, gap_ms, cause:"window_gpu", site:"batch_window"}],
 slots:{"0":47.4,"1":41.5,"2":41.6},
 decode_busy_s:9069.846, decode_tokens:1811368, engine_start:1798427904.82403}
```

注:`engine_start` 为小数 epoch(server 起后 +34.8s 引擎子进程);`decode_tokens`(1,811,368)≠ `totals.written`(1,804,221),口径不同,记账以 written 为准(Q2);`enabled:false`(§3-17 降级面)。

### A.4 /metrics requests[](12 条环,新在前;前 3 条)

```
r_1056: {path:"/v1/chat/completions", slot:0, time:1798444738.103221, duration_s:22.3,
  finish:"stop", prompt_tokens:100287, reused:100190, output_tokens:1441,
  prompt_ms:4.4, decode_tok_s:65.1, hit_rate:null, pcie_share:null, ssd_share:null,
  drafts_offered:1014, drafts_accepted:911, ttft_s:0.79, draft_len:2.72}
r_1055: {slot:0, time:1798444642.2342234, duration_s:95.2, finish:"stop",
  prompt_tokens:94485, reused:92866, output_tokens:5706, prompt_ms:765.6,
  decode_tok_s:60.5, drafts_offered:3456, drafts_accepted:3110, ttft_s:0.9, draft_len:2.2}
r_1054: {slot:2, time:1798444678.2569194, duration_s:46.1, finish:"stop",
  prompt_tokens:71685, reused:71520, output_tokens:3438, prompt_ms:385.2,
  decode_tok_s:75.5, drafts_offered:2515, drafts_accepted:2199, ttft_s:0.55, draft_len:2.77}
```

注:无 model 字段、无完成时间戳(仅 duration_s,0.1s 精度);hit_rate/pcie_share/ssd_share 降级为 null;reused⊂prompt(99.9%/98.3%/99.8% 命中);prompt_ms 仅新读(r_1056:97 新读/4.4ms=22,045 tok/s 与 last_timings 吻合)。

### A.5 /v1/status(关键节)

```
{service:"basalt", model:"Qwen4-35B-A3B", loaded:true, started:1798427870, uptime_s:16897,
 concurrency:{serving:3, requested:3, running:2, queued:0, preempted:0, preemptions:0},
 dialects:["/v1/chat/completions","/v1/messages","/v1/responses"],
 activity:{requests:1057, in_flight:1, last_request_at:1798444760},
 last_timings:{cache_n:100190, prompt_n:97, prompt_ms:4.4, prompt_per_second:22045.5,
   predicted_n:1441, predicted_per_second:65.1, read_ms:0.1, read_per_second:970000.0,
   decode_windows:530, decode_window_tokens:1441, draft_n:1014, draft_n_accepted:911},
 machine:{gpu:{name:"Tesla V100-PCIE-32GB", used_mib:29833.0, total_mib:32768.0,
   util_pct:98, temp_c:75, power_w:161.573}, ram:{used_gib:168.1, total_gib:255.7}}}
```

注:`activity.requests`(1057)= totals.requests(1056)+ busy(1);`prompt_n`(97)+`cache_n`(100,190)= prompt_tokens(100,287);`predicted_n`(1441)= output_tokens。

### A.6 /metrics?format=prometheus(token/requests 家族,16:01)

```
basalt_prompt_tokens_total{model_name="Qwen4-35B-A3B"} 84262981
basalt_generation_tokens_total{...} 1832063
basalt_prefix_cache_hit_tokens_total{...} 78678928
basalt_prefix_cache_query_tokens_total{...} 84262981   # == prompt_total(精确)
basalt_requests_finished_total{finished_reason="stop"} 1069
basalt_requests_finished_total{finished_reason="cancel"} 2
basalt_requests_finished_total{finished_reason="disconnect"} 3
basalt_draft_tokens_total{...} 1063693
basalt_draft_tokens_accepted_total{...} 767524          # 72.2% 接受率
basalt_kv_cache_used_tokens{...} 94613   (+ _peak 350379)
basalt_requests_running{...} 1 / waiting 0 / preempted 0 (+ peak 3/6)
basalt_time_to_first_token_seconds_bucket{le="+Inf"} 1071 / _sum 10398.65
```

注:**只导出非零 finished_reason 序列**(error/length 未出现)。与 15:59 /metrics 差值(prompt +1,534,848、generation +27,842、finished +18,约 2 分钟)一致,无矛盾。

### A.7 /slots(槽 0 idle 样本)

```
{id:0, n_ctx:1048576, is_processing:false, state:"idle", api:null, model:null,
 tok_s:0.0, generated:0, prompt_tokens:0, prefill_done:0, reused:null,
 ctx_used:101727, drafts_offered:1014, drafts_accepted:911, started:null, path:null,
 accept_pos:[0.919,0.904,0.864,0.868,0.908,0.885,0.917],
 accept_hist:[1.44, ...50 项], hit:null}
```

注:**空闲槽残留上一请求(r_1056)的 ctx_used/drafts_*/accept_pos/accept_hist**——§9.3 警示实锤;采集器只用 is_processing 字段(正确)。

### A.8 /health、/props、/v1/models(摘要)

```
/health: {status:"ok", max_context:1048576, model:"Qwen4-35B-A3B", images:true,
  api_key:false, loaded:true, loading:false, service:"basalt", percent:null, swap:null}
/props:  basalt={version:"0.10.0", capabilities:[answer_now, logprobs, documents]}
/v1/models: {object:"list", data:[{id:"Qwen4-35B-A3B", ..., status:{value:loaded},
  architecture:{input_modalities:[text,image], output_modalities:[text]},
  reasoning:{supported_efforts:[xhigh,high,low,none], default_effort:high},
  kv:{supported:[fp16,int8,k8v4], default:fp16}}], models:[同 data]}
```

---

## 13. 附录 B:/api/monitor 列表模式精确 JSON 形状(供采集器适配)

> lead 裁定(m00176 第 1 点):冻结为设置项 `engine.monitor_list_enabled`(默认 false),仅显式开启后轮询;`?id=X` 永久禁止。以下为列表模式(无参 GET /api/monitor)精确形状。

### B.1 顶层结构

```
{
  "requests": [ <record>, ... ],   // 满容量时 = 100 × 模型数;按 started_at 倒序
  "in_flight": 1,                  // int,当前在飞请求数
  "capacity": 100                  // int,= RECORDS(100) × 模型数(1 模型 → 100)
}
```

- **无分页参数**:一次全量返回(gather(),monitor.py:447-458),按 started_at 倒序。
- top_keys = `requests, in_flight, capacity`。

### B.2 记录字段(20 键,按序)

```
id, path, model, started_at, finished_at, state, stream, response_format,
input_truncated, output_truncated, reasoning_truncated, response_truncated,
tool_calls_truncated, error, http_status, usage, timings, wallclock_s, first_token_s
```

### B.3 在飞记录样本(generating)

```json
{
  "id": "2a82a29b81b8",
  "path": "/v1/chat/completions",
  "model": "qwen4-35b-a3b-ud-q8_k_xl",
  "started_at": 1798444888.606789,
  "finished_at": null,
  "state": "generating",
  "stream": true,
  "response_format": null,
  "input_truncated": true,
  "output_truncated": false,
  "reasoning_truncated": false,
  "response_truncated": false,
  "tool_calls_truncated": false,
  "error": null,
  "http_status": null,
  "usage": {},
  "timings": {},
  "wallclock_s": null,
  "first_token_s": 0.936
}
```

### B.4 完成记录样本(completed,含 usage/timings 键形)

```json
{
  "id": "...",
  "path": "/v1/chat/completions",
  "model": "qwen4-35b-a3b-ud-q8_k_xl",
  "started_at": 1798445137.1248593,
  "finished_at": 1798445143.2842534,
  "state": "completed",
  "stream": true,
  "http_status": 200,
  "error": "",
  "usage": {
    "prompt_tokens": 98278,
    "completion_tokens": 196,
    "total_tokens": 98474,
    "prompt_tokens_details": { "cached_tokens": 98056 },
    "completion_tokens_details": { "reasoning_tokens": 35 }
  },
  "timings": {
    "cache_n": 98056, "prompt_n": 222, "prompt_ms": 753.0,
    "prompt_per_token_ms": 3.392, "prompt_per_second": 294.8,
    "predicted_n": 196, "predicted_ms": 4742.5,
    "predicted_per_token_ms": 24.196, "predicted_per_second": 41.3,
    "read_ms": 386.9, "read_per_second": 573.8,
    "decode_windows": 101, "decode_window_tokens": 196,
    "draft_n": 132, "draft_n_accepted": 97
  },
  "wallclock_s": 6.158,
  "first_token_s": 2.888
}
```

### B.5 适配要点

| 项 | 值/类型 | 注意 |
|---|---|---|
| id | str,uuid4().hex[:12](monitor.py:135-159) | **≠ requests[] 的 r_NNNN**,id 空间不连通,对账须按 started_at 时间窗模糊匹配 |
| model | str | **内部适配器名**(qwen4-35b-a3b-ud-q8_k_xl),≠ /v1/models 的 Qwen4-35B-A3B,须名称映射 |
| started_at / finished_at | float epoch 秒(微秒精度) | 完成时间归属的精确来源;finished_at 在飞时为 null |
| state | str:generating / completed(/error 等) | 在飞记录 usage/timings 为空 {} |
| usage.prompt_tokens_details.cached_tokens | int | cached ⊆ prompt_tokens(98,056 ⊆ 98,278) |
| usage.completion_tokens_details.reasoning_tokens | int | 推理 token(输出子集) |
| *_truncated | bool | **仅布尔标志,无对话内容**——隐私安全 |
| http_status | int / null | 在飞为 null |
| error | str / null / "" | 完成记录可为空串 |
| 持久性 | 内存态 | server 重启即失;无落盘;100 条/模型 |

### B.6 /api/logs SSE(缓议,仅记录形状)

lead 裁定(m00176 第 2 点):环小(2000 行)、文本解析、重启即失——**不作为 Phase 3 依赖**,仅记录存在与形状,作未来 gap 回填候选。形状:SSE 文本流,每行带 `t`(epoch float ms)时间戳,含 done_line 完成事件(finish 词表同 §4.5);解析脆弱,不建议采集器依赖。

---

## 14. 附录 C:环形缓冲丢失量化(lead 问题 2)

| 维度 | 数值 | 说明 |
|---|---|---|
| 引擎累计完成(15:59:22) | **1056** | totals.requests,自 11:17:47 启动 |
| DB 观测行数(15:59) | **248** | r_0778…r_1055,覆盖率 **23.5%** |
| 缺失总数 | **808** | = 777 + 30 + 1 |
| — 监控前窗口 | **777** | r_0001…r_0777(11:17→14:34),采集器未运行,**永久不可得** |
| — 环形缓冲驱逐 | **30** | r_0840…r_0869 **连续块**,原因不可分解(单间隔突发 >12 完成 或 采集器离线窗),**永久丢失** |
| — 快照竞态 | **1** | r_1056 在 DB 读取与 /metrics 抓取之间完成 |
| Token 维度低计 | 引擎累计 prompt+written = **84,532,354** vs DB 今日 total = **20,463,996** | DB 仅捕获 **24.2%** |

**结论:环形丢失 + 监控前窗口导致 DB 系统性低计约 76% 的请求。这是 Phase 3 明细完整性的核心缺口。** `LostRequests`(engine.go:151-157)已能检测丢失(只记录不伪造),但**未暴露到 UI/DB/Snapshot**——建议 Phase 3 接入 gap 记录/告警,使低计可见、可量化。

---

## 15. lead 裁定与遗留问题记录

### 15.1 lead 裁定纳入(m00176)

1. **/api/monitor 列表模式** = 可选补充明细源,冻结为 `engine.monitor_list_enabled`(默认 false),opt-in 轮询;`?id=X` 单条模式**永久禁止**。精确 JSON 形状见附录 B。理由:100 条/模型 ≫ 12 条环,显著缩小明细缺口,且列表模式无对话内容;契约红线历史在,必须 opt-in 并记录裁定。
2. **/api/logs SSE** = 缓议,仅记录存在与形状(附录 B.6),作未来 gap 回填候选。
3. **totals 无 --totals-file 重启全归零** = 确认;强化「monitor.db request_log 是唯一持久账本、引擎 totals 仅用于进程内对账」的冻结结论(冻结文档 §2-8 修正表述)。
4. **written = 输出 token 累计**(非缓存写入)= 确认;PHASE2-CONTRACT 第 93 行表述错误,以 service_finish.py:106-108 为准(§10.2 O1)。
5. **剩余项已完成**:采集器 8,926,807 公式追踪(§6)、DB 时间戳(§7)、前缀和匹配(§0/§6)、实测 /metrics 对照(§3.2/附录 A)、finish 词表(§4.5)。

### 15.2 遗留问题(供主代理决策)

| # | 问题 | 建议 |
|---|---|---|
| L1 | disconnect 归属(mapFinish default→completed 缺陷) | Phase 3 显式映射 disconnect → cancelled/interrupted |
| L2 | LostRequests 未暴露 | 接入 gap 记录/告警,使环形丢失可见 |
| L3 | 引擎前失败(busy=False)不可观测 | 文档注明 failed 口径盲区;或评估服务层补偿计数 |
| L4 | 跨天归属口径(started_at vs 完成时间) | 冻结「以 started_at 为准」,注明跨午夜请求计入开始日 |
| L5 | /api/monitor 启用后的对账逻辑 | 按 started_at 时间窗模糊匹配(id 空间不连通)+ model 名称映射 |
| L6 | 契约 §3 第 93 行错误表述 | 冻结文档修正为「written=输出 token 累计」 |
| L7 | engine.go 注释「archive 保留」条件性 | 修正注释:存档保留仅在配置 --totals-file/--config 时成立 |

---

*报告结束。审计全程只读,未修改任何代码/数据库/引擎状态。唯一写入文件为本报告(docs/audit-phase3-basalt.md)。*
