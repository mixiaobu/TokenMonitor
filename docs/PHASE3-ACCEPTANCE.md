# TokenMonitor Phase 3 验收报告 — 精确 Token 统计与持久化

状态:**交付**(2026-12-28)。本文档是 Phase 3 的验收结论与证据清单,配合
`PHASE3-ACCOUNTING-FREEZE.md`(口径冻结,唯一事实来源)与
`audit-phase3-basalt.md`(引擎实测审计)阅读。

**一句话结论:Phase 3 把"今日用量"从口径不明、系统性偏低的单点数字,改造成
以 `request_log` 为唯一持久账本、daily/hourly 同事务物化、完整性与缺口如实披露、
引擎累计与监控记录双口径并陈的可对账体系;全部一致性不变量(I1–I5)与重启/溢出/
迁移场景均有自动化测试,并在真实 Basalt 0.10.0(9091)上完成只读对账。**

---

## 一、十二项交付

### 1. 最新 TokenMonitor.exe
- 路径:`TokenMonitor\build\bin\TokenMonitor.exe`,**18,242,560 字节**,构建于 2026-12-28 19:51:16。
- 含 Phase 3 全部 Go 变更(统计内核、API、延迟修复);前端经 `vue-tsc --noEmit && vite build` 嵌入。
- 运行实例:PID 36716,监听 `0.0.0.0:9191`,真实模式(demo_mode=false),引擎在线。

### 2. 实际 SQLite 文件路径
- 数据目录:`C:\Users\mixiaobu\AppData\Roaming\TokenMonitor\`(`%APPDATA%\TokenMonitor`)。
- 监控库:`monitor.db`(356,352 字节,WAL 模式,`-wal` 4,120,032 字节)——真实模式唯一账本。
- 演示库:`mock.db`(954,368 字节)——demo 模式专用,与 monitor.db 完全隔离。
- 配置:`config.json`(740 字节);`backups\` 含 Phase 3 前基线 `monitor-pre-phase3.db`。

### 3. 数据库结构及迁移说明
- `schema_version=2`。迁移启动时按序执行,旧库可升级(测试覆盖 v1→v2 数据保留)。
- **v1(Phase 2 基线)**:`daily_usage`、`request_log`、`metrics_history`。
- **v2(Phase 3 增量)**:新增表 `schema_version`、`usage_hourly`、`engine_instances`、
  `collector_checkpoints`、`usage_gaps`;`daily_usage`/`usage_hourly` 增列
  `completeness`('complete'|'partial'|'empty')、`gap_count`;`request_log` 增索引
  `idx_request_log_started/started/status/instance`。
- 单一事实源 = `request_log`;`daily_usage` 与 `usage_hourly` 是**同一事务内**重算的物化视图,不可能漂移。

### 4. Basalt 原始字段映射表
- 完整表见 `docs\basalt-adapter.md` §2(`/metrics` 23 顶层键 + `requests[]`/`totals`/`live`/`slots` 字段)。
- 关键映射(均已实测/源码核验):`totals.prompt`→input(含 cached)、`totals.reused`→cached
  (⊆ input)、`totals.written`→**输出 Token 累计**(非缓存写入,见 §12-2 修正)、
  `requests[].prompt_tokens/reused/output_tokens/prompt_ms/decode_tok_s/ttft_s`→请求级明细。
- 关系:`CachedTokens ⊆ InputTokens`;`PrefillTokens = InputTokens − CachedTokens`;`total = input + output`。

### 5. Token 统计口径说明
- 见冻结文档 §2(规则 1–14,全部上游源码确认 + DB 样本验证)。核心:
  - input(=prompt)包含 cached(reused);预填充 = input − cached。
  - **total = input + output**;cached 是 input 子集,绝不重复相加。
  - output 含被接受的 MTP 草稿,不含被拒草稿;reasoning/工具调用 token 计入 output。
  - 记账时点 = 请求完成时;取消请求按部分 prompt 记账;进行中请求不产生 usage 行。
  - 归因:一条请求整体归其**开始日**(`requests[].time`),跨午夜请求计入开始日。
  - 平均生成速度 = Σoutput/Σdecode_time(加权,仅 decode_time>0 且 output>0 行,无有效行→null)。
  - 缓存命中率 = Σcached/Σinput(Σinput=0→null)。

### 6. 原 8,926,807 Token 的来源审计结论
- **是一个"口径正确但不完整"的今日值**(审计报告一句话结论,`audit-phase3-basalt.md` L21)。
- 算式正确:今日、input+output、cached 不重复。它就是 15:04 时点 `request_log` 当日行
  `total_tokens` 之和(冻结文档 §0 L23)——**不是**演示数据,也**不是**引擎开机以来累计。
- 分母系统性偏低:只含"监控启动(14:34)后、且未被 12 条环形缓冲挤出"的请求。
  引擎自 11:17 起累计 ~943 请求,监控只记录到 136 条 → **低计约 76%**(审计 L622)。
- 且是时点快照:同一日 15:33 已增至 11,952,391 / 136 请求。
- Phase 3 的修正不是"算对",而是**让不完整可见**:completeness=partial、
  "用量统计自 2026-12-28 14:34:34 开始记录"、缺口如实入 `usage_gaps`。

### 7. 真实采集增量对账结果(真实引擎 9091,只读)
- 引擎实例:`1798449542-1c40dc310a-1798449542`(Basalt 0.10.0,commit 1c40dc310a,uptime ~2.6h)。
- **引擎累计(监控跟踪)== 监控记录数:489 == 489**(usage/status `engine.totals_requests`
  == `engine.recorded_requests`)。直接 `/metrics` 交叉核验:requests=459、prompt=40,992,710、
  reused=39,671,886、written=499,400(与监控 totals 在轮询容差内一致)。
- 当日(真实聚合):total≈79.2M、requests≈899、input≈76.4M、output≈1.2M、cached≈75.0M、
  缓存命中率≈96%、加权生成速度≈89 tok/s。
- 双口径并存且 UI 并陈解释:引擎累计(自实例 since 17:19:02,进程内、含引擎重启前归档、
  不受环形缓冲限制、引擎重启归零)vs 监控记录(自 first_recorded_at,仅监控启动后、受 12 条环形窗口限制)。
- 红线遵守:全程**未**调用 `POST /api/totals-reset`;未重启 Basalt;未发推理请求。

### 8. 重启前后数据对比(监控重启,引擎不动)
| 指标 | 重启前(PID 72652) | 重启后(PID 36716) | 结论 |
|---|---|---|---|
| first_recorded_at | 1798439674462 | 1798439674462 | **不变**(持久) |
| recorded_since | 1798453143351 | 1798453143351 | **不变**(持久) |
| 今日请求数 | 898 | 899 | +1(仅新增请求,无重复) |
| 今日 total | 79,078,375 | 79,239,774 | 随新请求增长 |
| recorded_requests / totals_requests | 488 / 488 | 489 / 489 | 仍相等,基线正确恢复 |
| instance_id | 1798449542-… | 1798449542-… | 不变(引擎未重启) |
| schema_version | 2 | 2 | 迁移幂等 |
- 结论:已记录数据**零丢失、零重复**;停机期间完成且被环形缓冲挤出的请求不可恢复,
  如实记 gap(kind=monitor_restart)。I5(重启前后 I1–I4 全保持)有自动化测试。

### 9. 自动化测试结果
- `go build ./...` EXIT=0;`go vet ./...` EXIT=0;`go test ./...` **全绿**
  (api 33s、config 17s、server、storage、basalt、metrics、mock 全 ok)。
- 前端 `vue-tsc --noEmit` EXIT=0(typecheck 绿);`wails build` 成功(前端 + Go 编译)。
- Phase 3 新增/扩展测试载体(冻结文档 §9):记账规则 1–14(accounting_test)、
  跨午夜归因、重启恢复(abnormal_test)、int64 溢出(>2^31)、v1→v2 迁移、保留分批、
  加权平均/命中率、筛选分页、**demo 隔离(TestDemoIsolation)**、API 一致性 **I1–I5**、
  usage/status+hourly(TestUsageStatusAndHourly 5 子测试)。

### 10. 真实概览页面截图
- `TokenMonitor\shots\phase3-overview-real.png`(1424×805,桌面布局,真实数据):
  在线 Qwen4-35B-A3B UD-Q8_K_XL-DQ8 / 0.10.0 / lapilli 0.17.0 / 量化 Q8_0 / 上下文 1,048,576;
  今日 Token 75.6M、输入 74.4M、输出 1.2M、请求 871、实时推理趋势图(有数据)、硬件摘要。

### 11. 真实用量页面截图
- `TokenMonitor\shots\phase3-usage-real.png`(页头):今日/昨日/近7天/近30天/自定义;
  总 Token 77.7M、输入 76.4M、输出 1.2M、缓存 73.4M、命中率 96%、请求 888、
  平均每次请求 87,464 Token/次、完整性·部分、"用量统计自 2026-12-28 14:34:34 开始记录"、今日小时趋势图。
- `TokenMonitor\shots\phase3-usage-daily-table.png`(下滚):每日统计表(日期/输入/输出/缓存/命中率/
  总Token/请求数/平均生成速度/完整性)+ **"引擎累计 vs 监控记录"对账区(481==481)** +
  数据目录/monitor.db 路径/采集模式/保留天数(请求 30 天、历史 366 天)。

### 12. 尚未解决的统计限制(如实披露,冻结文档 §11 + 审计)
1. **明细覆盖 = 监控启动后的环形缓冲窗口**;启动前/被挤出的请求不可恢复(本实例引擎 ~943 请求只记录 ~136,低计约 76%)。
2. **跨午夜请求整体归开始日**,误差上界 = 单请求时长(通常 ≤ 数分钟)。
3. **"引擎累计"与"监控累计"两口径并存**,UI 必须同时呈现并解释差异(已实现)。
4. **totals.requests 引擎重启归零**(无 --totals-file),对账以进程内窗口为限;request_log 是唯一持久账本。
5. 平均生成速度仅在有有效解码时段的行上有值,否则 null。
6. **引擎前失败(4xx/解析错,busy=False)不可观测**——`_settle_request` 不记账,failed 仅覆盖引擎内失败(审计 Q4)。
7. `gaps.decode_tokens` 与 `totals.written` 口径不同(差约 7,147),**记账以 totals.written 为准**(审计 Q2)。
8. `/api/monitor` 列表模式(id 空间为 uuid,≠ requests[] 的 r_NNNN)仅可作**可选补充**(默认关闭),对账须按时间窗而非 id(审计 Q7)。

---

## 二、最终回复必须明确回答的 A–J

> 以下每条均给出结论 + 证据(file:line / 实测 / 测试),不以"全部通过"替代。

**A. 输入 Token 是否包含缓存命中?**
**包含。** input(=prompt_tokens)是 cached(reused)的超集;实际预填充(新读)= input − cached。
证据:冻结文档 §2-1(三处上游证据);真实样本 r_0943:input=100,471、cached=95,916、
prefill=4,555=100,471−95,916;审计 C5 ✅(prompt_tokens ⊇ reused,四处证据,`audit-phase3-basalt.md` L314)。
当前真实:今日 input≈76.4M 含 cached≈75.0M(命中率≈96%)。

**B. 当前总 Token 的准确计算公式是什么?**
**total = input + output。** cached 是 input 的子集,**绝不重复相加**。
派生:缓存命中率 = Σcached/Σinput(Σinput=0→null);加权平均生成速度 = Σoutput/Σdecode_time
(仅 decode_time>0 且 output>0 的行,无有效行→null,不是 0)。
证据:冻结文档 §2-2、§3-3;样本 100,471+2,436=102,907=total;审计 C6 ✅(output 不含被拒 MTP 草稿,
service_finish.py:106-108)。

**C. 之前显示的 8,926,807 是否真是今日用量?**
**是"口径正确但不完整"的今日值,不是演示数据。** 它就是 15:04 时点 `request_log` 当日行
`total_tokens` 之和(算式:今日、input+output、cached 不重复——都正确)。但分母系统性偏低:
只含监控启动(14:34)后、未被 12 条环形缓冲挤出的请求;引擎自 11:17 起 ~943 请求只记录到 136 条
(**低计约 76%**,审计 L21/L622),且它是时点快照(15:33 同日已 11.95M/136)。它**不是**引擎开机以来累计。
Phase 3 的修正 = 让这种不完整**可见**(completeness=partial + "统计自 14:34:34 开始" + gap 记录)。

**D. 软件关闭期间的数据是否能够恢复?**
**分两层。** ① 已记录的明细/聚合:**能**——request_log/daily_usage/usage_hourly 持久化于
monitor.db(SQLite),重启不丢。实测:first_recorded_at 与 recorded_since 重启前后**不变**,
今日请求 898→899(仅 +1 新请求)。② 关闭**期间完成**的请求:**不补记**——采集器重启后首次轮询
重建基线(冻结文档 §4.2:首次 delta=0),停机期间被环形缓冲挤出的请求永久缺失,如实记
`usage_gaps`(kind=monitor_restart)。引擎 totals 含停机期间请求(进程内),但引擎重启即归零。

**E. Basalt 重启后是否重复统计?**
**不重复。** 引擎重启 → commit/started 变 → 新实例 ID(`<since>-<commit>-<started>`),监控检测后
重置对账基线并记 gap(engine_restart)(冻结文档 §4.2)。request_log 主键 = `<instance_id>:<r_NNNN>`,
实例 ID 隔离不同进程 → 全局无冲突,`INSERT OR REPLACE` 幂等(§4.1)。计数器回退检测:totals 任一键
减小 → 重置基线 + 记 gap(counter_reset),**绝不回减**已记账数据(§2-9)。每日统计(request_log 聚合)
不受引擎重启影响。实测:当前实例引擎累计(489)== 监控记录(489),无重复。

**F. 是否可以准确统计短请求?**
**计数准确,明细有边界。** ① Token/请求数聚合:准确——记账在请求完成时(§2-6),totals.requests
每完成一个 +1(与时长无关),监控按增量入队,短请求被完整计入。② 单条明细:受引擎 12 条环形缓冲限制
——审计 L145"覆盖小于轮询间隔的短请求、并发槽位快速复用……无法从引擎侧保证";若两次轮询(默认 1s)
间完成 >12 个短请求,较旧明细被挤出(gap=ring_overflow),但**聚合仍准确**。③ output=0/decode_time=0
的纯 prompt/极短请求不进加权生成速度分母(§3-3),但 token 照常计入。

**G. 请求明细是否完整?**
**不完整(设计使然)。** 审计 L145 明确结论:"明细不可完整获取"——引擎无持久化请求事件存储,
三条明细源全是内存环。唯一持久、可对账的账本是 monitor.db `request_log`,但它只能记录"被观测到"的
请求;启动前/环形丢失的请求永久缺失(当日低计约 76%)。缺口如实入 `usage_gaps`
(ring_overflow/monitor_restart/engine_restart/counter_reset),UI 以"引擎累计 vs 监控记录"双口径
并陈解释。可选:开启 `engine.monitor_list_enabled`(默认 false)用 `/api/monitor` 列表模式(100 条/模型)
缩小明细缺口(无对话内容,按时间窗对账)。

**H. 跨天统计是否存在误差?**
**存在一个小而有界的误差,且已冻结策略。** 跨午夜请求**整体归其开始日**(冻结文档 §3.2),
因此开始日被多计、次日被少计该请求的 token,误差上界 = 单请求时长(通常 ≤ 数分钟,§11-2)。
选择开始日而非完成日的理由:`requests[].time` 是唯一精确引擎事件时间戳,完成时间归因会随监控
宕机/轮询延迟漂移,开始时间不漂移;计数与 token 用同一边界 → 各视图天然一致。日界 = 用户本地时区
自然日,`AddDate(0,0,1)` 实现(DST 安全;中国无 DST 但实现时区无关地正确,§3.1)。

**I. 各接口是否基于同一统计数据源?**
**是。** 单一事实源 = `request_log`;`daily_usage` 与 `usage_hourly` 在**同一事务**内重算(物化视图,
不可能漂移,§3.4)。一致性不变量(§6.3,全部有测试):I1 `overview.today`==`usage/summary?range=today`
(同一 Aggregate);I2 `Σdaily`==`Σhourly`==`summary`==`Σrequest_log`(区间);I3 requests 计数==区间
request_log 行数(所有终态);I4 加权平均==Σoutput/Σdecode_time;I5 监控重启前后 I1–I4 全保持。
"引擎累计"(totals)是**另一个**口径(进程内、供对账),UI 明确不与监控记录混用。

**J. 哪些结论经过真实引擎验证?**
**经真实 Basalt 0.10.0(127.0.0.1:9091,commit 1c40dc310a)验证(审计 §10 C1–C12 ✅ + 实测对账):**
- input ⊇ reused / total=input+output / output 不含被拒草稿(C5、C6);
- totals.since 语义、无存档重启归零(C2)、requests_done 重启 r_NNNN 重来(C3)、requests[] 12 条环(C4);
- 五推理端点共用同一组计数器(C9)、live.tok_s 为 2s 窗聚合(C10)、finish 词表映射(C11)、
  _settle_request 仅 busy 记账(C12)、/slots 空闲槽残留(C7)、activity.requests=totals.requests+busy(C8);
- **written = 输出 Token 累计(推翻契约第 93 行"缓存写入",O1 ❌,service_finish.py:106-108)**;
- 引擎累计 == 监控记录(489==489)+ 直接 /metrics 交叉核验;当日真实聚合(79.2M/899/96%)。
**尚未经真实引擎样本充分验证(代码/逻辑正确,待真实样本或边界触发):** 跨午夜真实样本(中国无 DST,
逻辑已测试)、Q3 disconnect→interrupted 映射(已修复+测试,但当前 DB 未出现 disconnect)、
Q4 引擎前失败不可观测(只能披露,无法从引擎侧观测)。

---

## 三、本轮附加修复:延迟根因(用户追加问题)

**现象**:engine/status 0.85–1.86s、overview 3.5–5.6s、usage/status ~0.7s,且振荡。
**根因(goroutine dump 确诊)**:两个 Tick 循环同时卡在 `c.intervals()`(app.go)→ `Store.Get()`
(config.go)→ `RefreshNetwork` → `net.Interfaces()`/`GetAdaptersAddresses`(慢 syscall)。
`Get()` 每次无条件枚举网卡,而 intervals 回调只需 2 个 int;每 Tick(~100ms×2)在 `c.mu` 内执行
→ 所有 handler 被阻塞。
**修复**:`Store.Get()` 改为轻量(只返回 masked 快照,不再每次刷新网络);新增
`CollectionIntervals()`/`DemoMode()` 轻量读;新增 `GetWithNetwork()`(刷新网络)仅供
`GET /api/v1/settings` 使用(网络字段仅该端点暴露,grep 确认无其他 handler 读 `.Network.*`)。
**效果**(实测,同一台机器):

| 端点 | 修复前 | 修复后 |
|---|---|---|
| engine/status | 0.85–1.86s | **~30ms** |
| overview | 3.5–5.6s | **~37ms** |
| usage/status | ~0.7s | **~30ms** |
| usage/summary | — | **~4.6ms** |
| settings | ~0.7s | ~733ms(冷端点,仅 App 挂载时调用一次,非阻塞;返回实时网络字段) |

临时诊断脚手架(pprof `main.go`、`cmd/diaglat/`)已回滚删除;`go build/vet/test` 复绿。