# TokenMonitor Phase 3.5 统计契约(双通道)

状态:**契约冻结**(2026-12-28)。本文件是 Phase 3.5 所有实现的**唯一事实来源**,配合
`PHASE3.5-COUNTER-MATRIX.md`(累计计数器能力矩阵,证据)与
`PHASE3.5-MONITOR-LIST-RESEARCH.md`(/api/monitor 明细源研究,证据)阅读。
上一阶段口径见 `PHASE3-ACCOUNTING-FREEZE.md`(v2 基线)。

**核心变化:统计从「request_log 单一来源」改为「双通道独立」。**
通道 A(累计计数器增量)驱动聚合(日/时/今日/缓存/请求数);通道 B(请求明细)驱动
request_log(明细/耗时/状态/对账)。两通道**独立采集、独立入账、禁止互相相加**。

硬约束(全程):不开始 GPU 采集;不重设计现有 UI;不新增一级菜单(维持概览/用量/系统/设置);
不替换技术栈;不调用 `totals-reset` 等重置接口;不修改 Lapilli 引擎配置;完成 Phase 3.5 即停。

---

## 一、双通道架构

### 通道 A — 累计统计(聚合的权威来源)
- **数据源**:`GET /metrics` 的 `totals`(per-model)+ `since`/`commit`/`started`。
  字段:`requests / prompt / reused / written / prompt_ms / decode_ms`。
- **语义**(经 `PHASE3.5-COUNTER-MATRIX.md` 源码+实测确认):
  - 进程内**单调递增**(唯一累加点 `service_finish.py:105-108`,只 += 不回减)。
  - **仅请求完成时更新**(settle,finally 块;开始时不计)。
  - **含缓存命中**:`reused` 独立字段(封顶 prompt)。
  - **含取消/断连/错误**(进过引擎的,按部分量计入);**不含引擎前失败**(4xx/队列拒绝/排队中取消)。
  - **服务进程重启即归零**(当前部署无 `--totals-file`;`since==started`)。
  - per-model(本机单模型);`r_NNNN` 跨模型会冲突,不可做全局键。
- **驱动**:`daily_usage` / `usage_hourly` / `usage/summary`(今日/昨日/小时/天/趋势/输入输出/缓存/请求数)。
- **派生**:`prefill = prompt − reused`(实际预填充);`cache_hit_rate = Σreused / Σprompt`(同一快照整数)。
- **缺口检测**:`delta < 0` → 计数器重置,记 `usage_gaps`,不回减。

### 通道 B — 请求明细(明细的唯一来源)
- **数据源**:`GET /api/monitor`(每模型 100 条环形,`RECORDS=100`,`monitor.py:17`)。
  - 每条:`{id(hex=uuid4[:12]), path, model, started_at, finished_at, state(completed|queued|generating),
    usage{prompt_tokens, completion_tokens, cached_tokens(prompt_tokens_details), reasoning_tokens},
    timings{cache_n, prompt_n, prompt_ms, predicted_n, predicted_ms, predicted_per_second,...},
    wallclock_s, first_token_s, http_status, error, *_truncated}`。
  - **列表模式即去正文视图**(`_SUMMARY_SKIP` 排除 input/output/reasoning/response/tools/tool_calls);
    落库所需的 token/时间字段全有。**正文只能 `GET /api/monitor?id=X` 单条**(205–218 KB/条)。
  - **无分页 / 无 limit / 无 fields 裁剪 / 无按 id 增量**(未知参数静默忽略);按 `started_at` 倒序;含进行中请求。
- **驱动**:`request_log`(明细/耗时/状态/单请求速度/单请求 Token/分页/对账)。
- **回退**:`/api/monitor` 不可用(404/旧版本)→ 回退 `/metrics requests[]`(12 条,`r_NNNN` id,无 model 字段)。
- **两套 id 空间不对应**:`r_NNNN`(完成时生成,进程内单调,无回绕,server 重启归零)≠ hex(到达时生成,
  进程内稳定,跨热重载/崩溃重启延续,server 重启全新)。**不可按 id join 两通道。**

### 禁止
- 禁止把通道 A 累计结果与通道 B 明细结果**直接相加**。
- 禁止重复计算同一批 Token(单源切换保证:同一请求只由一条通道入账聚合)。
- 逻辑输入不完整时,不得把「不完整输入 + 完整输出」相加后标总 Token 完整。
- 禁止用估算虚构缺失 Token 数量。

---

## 二、数据库 schema v2 → v3(迁移)

现有 v2 表(基线,见 `internal/storage/sqlite.go:64-137`):`schema_version / settings /
daily_usage / request_log / usage_hourly / engine_instances / collector_checkpoints / usage_gaps / metrics_history`。

### v3 变更(增量迁移,禁止清空用户库;迁移前一致性备份)
1. **`collector_checkpoints` 扩展**(通道 A 基线,驱动重启恢复):
   新增列 `totals_cached_at_checkpoint INTEGER`、`totals_written_at_checkpoint INTEGER`、
   `totals_prompt_ms_at_checkpoint INTEGER`、`totals_decode_ms_at_checkpoint INTEGER`、
   `generation INTEGER NOT NULL DEFAULT 0`(计数器代次,重启检测)。
   (现有列 `instance_id / last_request_id_seq / totals_requests_at_checkpoint / totals_prompt_at_checkpoint / updated_at` 保留。)
2. **`daily_usage` 增列** `prefill_tokens INTEGER`(通道 A:input−cached);`completeness`/`gap_count` 保留。
3. **`usage_hourly` 增列** `prefill_tokens INTEGER`;`completeness` 保留。
4. **新表 `request_content`**(通道 B 正文侧表,独立保留 3–7 天,可配置):
   `id TEXT PRIMARY KEY`(与 request_log.id 同值)、`model TEXT`、`output_text TEXT`、
   `reasoning_text TEXT`、`tool_calls_json TEXT`、`created_at INTEGER`。
   **不塞进 request_log**(保护聚合/保留/备份)。COALESCE 守卫(非空不覆盖)。
5. **`usage_gaps` 保留**(缺口检测);`engine_instances` 保留。
6. **对账/完整性为派生**(计算得出,不新建表):按指标 complete/partial/unknown/estimated_time。

迁移:`SchemaVersion()` v2→v3 顺序执行;`migrate()` 内 `ALTER TABLE ... ADD COLUMN`(幂等,
`IF NOT EXISTS` 语义用 PRAGMA table_info 检查);新表 `CREATE TABLE IF NOT EXISTS`。
**v1→v2→v3 全程数据保留**(测试覆盖)。

---

## 三、通道 A:增量统计与重启恢复

### 增量计算
- 每采样周期(默认 1s,`engine_interval_ms`)取 `totals`,与 `collector_checkpoints` 基线相减:
  `Δrequests = cur.requests − base.requests`,`Δprompt / Δcached / Δwritten / Δprompt_ms / Δdecode_ms` 同理。
- `Δ < 0`(任一计数器)→ 判定重置:记 `usage_gaps(kind=counter_reset)`,基线重置为当前值,**不回减聚合**。
- 增量归属:按**采样时刻的本地日/时**归入 `daily_usage`/`usage_hourly`(1s 粒度,极少跨天;
  跨天边界采样 → 该增量标 `estimated_time`,禁止全部强记当日,禁止伪装精确逐小时)。

### 重启恢复(§5 核心)
- 重启时加载 `collector_checkpoints`(同 instance):
  - **同实例且语义连续** → `恢复增量 = 当前累计 − 持久化基线`,同事务持久化增量 + 更新基线。
    示例:关前 input=1000000/requests=300,重启后 input=1300000/requests=350 → 恢复 input=300000/requests=50。
  - **跨自然日** → 优先按可靠请求时间(通道 B 明细)分配;无法归属 → 保留已确认总增量 + 单独标记
    `estimated_time` 部分,禁止全部计入当日。
  - **实例变化** → 不得用新实例计数器减旧实例基线;重基线(记 gap,`kind=instance_change`)。
  - **累计回退** → 检测重置记事件(同上 Δ<0)。
- **恢复增量与更新基线必须同一事务提交**。
- **连续重启 10 次不得重复增加**(基线随每次提交前进;重放同一采样幂等)。

### 完整性(通道 A)
- 通道 A 提供 token/请求数(引擎在线期间完整)。引擎前/停机期间缺口如实记 `usage_gaps`。
- 通道 A 不感知引擎前失败(4xx/队列拒绝)→ 该盲区由 Prometheus 拒绝计数器兜底(可选,§九)。

---

## 四、通道 B:明细采集、去重、自适应频率

### 单源切换
- `/api/monitor` 可用时作**唯一明细行源**;`/metrics requests[]`(12)停产行只作回退。
  deque(100)⊇ring(12),首次列表拉取无缝接棒,不丢不重。
- 代价(可接受):丢 slot/pcie_share/ssd_share/draft_len;`duration_s`→`wallclock_s` 语义变(映射见研究文档)。

### 去重(§7)
- 明细主键 = `<instance_id>:<hex-id>`(request_log.id 存此复合键或 hex-id+instance 列;现 schema id 为 PK,
  存 `<instance_id>:<hex>`)。
- **只提交终态(completed/error)行** → 状态机单向(monitor.py finish 只写一次),字段只增不减,
  `INSERT OR REPLACE` 退化为同值重写,**幂等安全**(采集器重启重拉无害)。
- 保证:已完成记录不回退生成中;非空字段不被未知值覆盖;已记录 Token 不因旧快照回退;
  重复事件不增汇总;同一请求活动→完成只记账一次;历史明细与实时观察不重复累计。
- **进行中请求**(queued/generating)不落库(只终态落),避免半态污染;挤出 deque 的进行中请求计入 gap。

### 正文采集(request_content)
- 每个**新终态 id** 拉一次 `?id=X`(单飞、每周期 ≤8、404 容忍不重试)。正文 404(被挤出)→ 行照落、正文缺席。
- 正文入 `request_content` 侧表;只存 output+reasoning+tool_calls(降级可配),**不存 input 全文**(可配)。

### 自适应频率(避免空闲每秒下载 100 条)
- 唤醒信号**免费复用** 1s `/metrics` 轮询的 `totals.requests` 增量。
- 活跃期:列表 3s 一次;正文每新终态 id 一次。连续 5min 无增量 → 30s;30min → 120s。
- 通道 B 故障独立退避,**绝不影响通道 A**。

### 自动能力识别(§6,零配置)
- 连接/重连/实例变更时 `GET /api/monitor` 探测,按响应形状(capacity≥12、必需字段集、model 字段)记能力。
- 404(分端口/旧版本)→ 回退 `requests[]`;401 → 带 key 重试一次;正文能力用一次 `?id=` 确认(每会话 ≤1 次)。
- **不探测参数能力**(未知参数静默忽略,测不出)。`engine.monitor_list_enabled` 保留 auto/on/off 手动覆盖,默认 auto。
- 禁止保存/打印/SSE 转发:提示词、回答内容、思考过程、API Key、Authorization、工具调用正文。

---

## 五、历史汇总独立持久化(§8)

- 请求明细保留 **30 天**;统计(daily/hourly)保留 **366 天**。
- **daily_usage/usage_hourly 由通道 A 驱动**(非从 request_log 重算)→ 删除明细不影响聚合。
- 删除 45 天前明细后:45 天前每日统计仍在,输入/输出/缓存/请求数/生成时间均不变;重启后一致;迁移后一致。
- **历史汇总重建不得使用缺失的明细覆盖已确认的聚合**(通道 A 聚合独立于明细,天然满足)。
- 现有用户数据迁移前一致性备份;**禁止清空用户 monitor.db**。

---

## 六、对账与完整性(§9)

- 同实例、同时间范围、同协议范围、同口径下比较:引擎累计增量 / 已记录明细增量 / 数据库统计增量 / 前端显示增量。
- 分别计算:**请求覆盖率 / 输入 Token 覆盖率 / 输出 Token 覆盖率 / 缓存 Token 覆盖率**。
  覆盖率 = 通道 B 明细增量 / 通道 A 累计增量(同窗口)。
- **只在分母可靠且范围一致时显示覆盖率;无法确定返回 null**。
- 禁止:全部引擎开机累计 vs 监控启动后明细直接对比;用请求缺失比例代替 Token 缺失比例;
  把明细缺少的请求数直接换算成缺失 Token 数。
- 统计状态(按指标记录,避免单字段缺失拖垮全部):`complete / partial / unknown / estimated_time`。

---

## 七、API 契约(v1,保持兼容,增量扩展)

- `GET /api/v1/usage/summary` → 今日/昨日(通道 A 驱动)+ `completeness` + `cache_hit_rate`(同快照)+ `prefill`。
- `GET /api/v1/usage/daily` / `usage/hourly` → 通道 A 驱动 + `completeness` + `prefill`。
- `GET /api/v1/usage/requests` → 通道 B(request_log)分页 + `recorded`/`confirmable`(已记录/可确认,仅窗口一致时)。
- `GET /api/v1/usage/status` → + 通道 A/B 状态 + `completeness` + 对账(覆盖率)+ `data_dir`/`monitor_db`/`mock_db`。
- `GET /api/v1/settings` → + `net_latency`{p50_ms, p95_ms, samples, measured_at}(§八);网卡地址异步。
- 所有响应保持 camelCase→snake_case 既有约定;新增字段向后兼容(前端可选消费)。

---

## 八、接口延迟优化(§11)

- 上一阶段已解决 `net.Interfaces()` 在高频采集锁内阻塞;**当前 settings 冷端点仍 ~733ms**。
- 优化:独立网卡地址缓存 + 网络信息后台刷新 + 合理缓存有效期 + 手动刷新地址 + 设置常规数据与网卡枚举解耦 +
  **禁止全局锁内网络枚举**。设置页首次打开普通配置立即展示,网卡地址异步加载,不阻塞概览/用量/采集器。
- 真实环境测 P50/P95/最大延迟:endpoints = overview / engine/status / usage/summary / usage/daily / settings / SSE;
  分别测**单客户端 / 三客户端 / 五客户端**;不得影响正常推理。

---

## 九、前端展示(§10,低干扰)

- 维持四个菜单与现有布局;概览不堆积技术信息。
- 概览主显:今日 Token / 输入 / 输出 / 生成吞吐 / 请求次数 / 当前并发。
- 统计不完整 → 低干扰简短标识「部分统计」;点击/悬停显示:统计开始时间 / 数据来源 / 缺口时间 / 受影响指标。
- 用量页:主数据用通道 A 聚合;请求记录区可显示「已记录 898 条 / 可确认总请求 900 条」(仅窗口与口径一致时)。
  不长期并排堆引擎内部累计值。缓存命中率用同一统计快照;缓存命中指标辅助位展示实际预填充 Token。
  保留桌面及手机查看完整数字的能力。
- 设置页:网卡延迟展示(异步,P50/P95)。

---

## 十、独立准确性验收(§12,模拟引擎 + 临时 SQLite)

15 项专项测试(详见 spec §12;Agent F 实现):
1 环形溢出(100 完成/明细 12/累计 100,覆盖率 12%,禁伪造 88);2 大量短请求(两次采样间 30 请求);
3 关闭后恢复(基线→+100000→同实例重启→恢复准确,再重启不重复);4 引擎重启(旧 1000000/新 5000,不出现负值/不重复旧实例);
5 部分字段回退(输入递增/输出重置,独立处理);6 跨天(23:59:59/00:00:01,有/无准确事件时间);
7 明细清理(180 天历史,保留 30/366,清理后 180 天统计不变);8 重复采样(同快照 100 次,聚合不变);
9 乱序响应(新先Old后,不回退);10 数据库异常(提交失败→重启→重放,无重复);
11 请求列表容量(12/100 缓冲,自动补全+去重);12 真实/演示切换 20 次(真实库不污染);
13 大数字(>100 亿 Token,SQLite/Go/API/前端);14 不同时间范围对账(未对齐窗口不算错覆盖率/命中率);
15 重复创建 Collector 50 次(不重复记账/不丢基线/不泄漏 goroutine/不重复轮询)。

---

## 十一、真实环境验证(§13,只读)

- 允许访问本机 Basalt 只读接口;**不重启 Basalt / 不清缓存 / 不发人工推理 / 不改推理参数**。
- 允许正常关闭并重启 TokenMonitor。自然业务流量期间真实对账。
- 记录:起止时间 / 引擎实例 / 输入输出缓存请求累计起止值 / 监控库对应变化 / 前端对应变化;不支持字段写明。
- 实测一次:关闭 TokenMonitor → Basalt 继续运行 → 再启动 TokenMonitor。
  **若期间无自然新请求,不得声称已完成真实增量恢复验证**(用模拟测试补充)。

---

## 十二、最终构建与交付(§14)

`go test ./...` + `go vet ./...`(+ 支持时 `go test -race ./...`)+ 前端类型检查 + 生产构建 + 现有布局回归。
正式 EXE 用 `wails build`,确认含最新前端资源,保留已有用户库与设置。

交付 10 项:① 最新 TokenMonitor.exe;② 更新后的统计架构文档;③ 累计计数器能力矩阵;④ 数据库迁移说明;
⑤ 真实业务流量对账结果;⑥ 关闭重启恢复测试结果;⑦ 历史清理测试结果;⑧ 接口性能测试结果;
⑨ 最新概览和用量页面截图;⑩ 尚未解决的数据准确性限制。

**最终必须明确回答 A–J**:
A 今日 Token 是否仍完全依赖 request_log? B 明细遗漏后哪些累计仍准? C 输入/输出/缓存是否都有独立累计计数器?
D 关闭期间数据能否恢复? E 之前 76% 缺失率怎么算? F 76.4M/75.0M/96% 是否同窗口? G /api/monitor 是否已自动启用?
H 删除 30 天前请求记录是否影响 366 天历史统计? I 已确认统计是否仍可能重复累计? J 当前最严重的剩余统计限制?

---

## 十三、Wave 2 代理分工与接口

| 代理 | 负责 | 关键接口/产出 |
|---|---|---|
| **B** 通道 A | totals 增量引擎 + 基线持久化 + 重启恢复 + 跨天归属 + 增量入账 daily/hourly | `collector/basalt` 增量逻辑 + `collector_checkpoints` 扩展;输出聚合到 storage |
| **C-impl** 通道 B | /api/monitor 轮询 + 正文侧表 + UPSERT 去重 + 自适应频率 + 自动识别 | `collector/basalt` 明细采集 + `request_content`;输出 request_log |
| **D** 迁移/保留 | schema v2→v3 迁移 + 保留清理(30/366,独立) + 一致性备份 | `storage/phase3.go` migrate v3 + 清理任务 |
| **E** 前端/API | handlers + DTO + 前端(完整性标识/缓存命中+预填充/已记录可确认/设置延迟)+ settings 网卡缓存 | `internal/api/handlers.go` + `frontend/src` |
| **F** 测试 | 15 项专项 + 对账 + 破坏性场景(临时库/模拟引擎) | `*_test.go`(storage/api/collector) |

主代理(lead):先冻结本契约 + 两研究文档;集成各代理产出;真实环境对账 + 重启实测 + wails build + 截图 + A–J。

**接口边界(防重复/防冲突)**:
- 通道 A 只写 `daily_usage/usage_hourly/collector_checkpoints/usage_gaps`;**不写 request_log**。
- 通道 B 只写 `request_log/request_content`;**不写 daily_usage/usage_hourly**。
- 迁移(schema v3)由 D 统一负责;B/C 依赖 D 的 schema,先行约定列名(见 §二)。
- handlers/DTO 由 E 统一负责;B/C 提供采集器状态字段,E 暴露到 API。
- 所有破坏性测试用临时库/模拟引擎/脱敏副本,禁止动用户 monitor.db。