# TokenMonitor Phase 3.5 收尾(Phase 4 · Agent E)

状态:**定稿**(2026-12-29)— Agent E 整理。配套事实来源:`PHASE3.5-DELIVERY.md`(§二 cache_hit_rate 缺陷)、
`PHASE3.5-CONTRACT.md`(契约)、`PHASE3.5-COUNTER-MATRIX.md`(计数器能力矩阵)、`PHASE3-ACCOUNTING-FREEZE.md`(v2 基线)、
`audit-phase3-basalt.md`(部署取证)。所有权:`internal/collector/basalt/**`、`internal/storage/**`、本文;
`handlers.go`/`model/types.go`/lapilli 引擎未改动(需要的 handlers.go 改动见 §五,报 lead)。

## 〇、结论摘要

| # | 任务 | 状态 | 一句话结论 |
|---|---|---|---|
| 1 | adaptive_secs | 采集器侧已正确,API 被 handlers.go 断言 bug 挡住 | 引擎不暴露该字段;阶梯是监控侧策略,采集器已实现并有测试;always-0 的根因是 handlers.go 类型断言永不命中(§一、§五) |
| 2 | last_delta_requests | 同上 | 采集器侧已正确(*int64,null 语义已测试);always-null 根因同为 handlers.go 断言 bug(§二、§五) |
| 3 | cache_hit_rate > 1 | 已修复 + 测试 | 聚合层(Σ/Σ)无罪;残余两个代码洞已修:NULL 基线升级过渡(channela.go)+ writeCheckpointLocked 错误路径(accounting.go)(§三) |
| 4 | --totals-file | 调查完成(只读) | 引擎**支持且默认开启**(有 config 时);Phase 3.5 表述应修正为「当前部署未启用」;建议在 bat 中显式加 flag(§四) |

验证(2026-12-29,PATH 前置 `C:\Users\mixiaobu\sdk\go1275\go\bin`,模块 `tokenmonitor`):
`go build ./...` ✓、`go vet ./internal/collector/basalt/... ./internal/storage/...` ✓、
`go test ./internal/collector/basalt/... ./internal/storage/... -count=1` 全绿(basalt 19.1s / basalt/metrics / storage 3.2s)。

---

## 一、adaptive_secs(通道 B 自适应轮询间隔)

### 现象
`GET /api/v1/usage/status` 的 `channel_b.adaptive_secs` 恒为 0(Phase 3.5 标记为占位字段)。

### 调查:该字段的权威来源在哪?
- **引擎不暴露自适应间隔**:`/metrics`(totals/requests/status)与 `/api/monitor` 均无 adaptive-interval 字段
  (能力矩阵九行主干+补充行已穷举两端点字段)。自适应间隔本来就是**监控侧策略**:契约 §四 定义
  active 3s / quiet(≥5min 无增量)30s / idle(≥30min)120s 阶梯。
- **采集器侧实现早已存在且正确、有单测**(本轮核验,无需改动):
  - `basalt/channelb.go:86-99` `chBAdaptiveSecs`:按 `chB.lastActivity` 实现真实 3/30/120 阶梯(从未观测到活动 → 120);
  - `basalt/channelb.go:105-110` `chBAdaptiveReport`:`chB.listActive` 时返回真实阶梯;通道 B 回退 `/metrics requests[]`
    时返回有效明细节奏 `engineMS/1000`;
  - 活动唤醒信号:`basalt/channelb.go:119-133` `chBNoticeMetrics` —— 免费复用 1s `/metrics` 的 `totals.requests` 增量,
    计数上升即刷新 `lastActivity`(阶梯弹回 3s 活跃档);
  - 接线:`basalt/status.go:124`(`ChannelBStatus().AdaptiveSecs = c.chBAdaptiveReport()`)。

### 根因(API 恒 0):handlers.go 类型断言永不命中
`handlers.go:786` 用 `any(h.deps.Hub).(channelBStatusProvider)` 探测可选接口,但本地接口
(`handlers.go:672-674`)要求**单返回值** `ChannelBStatus() model.ChannelBStatusInfo`,而 hub 的真实方法
(`collector/collector.go:389-395`)签名是 `(st model.ChannelBStatusInfo, ok bool)` —— **双返回值方法不满足单返回值接口**,
断言恒为 false → 永远走 `fallbackChannelBStatus`(`handlers.go:851-859`),而 fallback 从不设置 `AdaptiveSecs`
(`handlers.go:849-850` 注释自述「AdaptiveSecs 保持 0,待采集器上报可选接口后由权威值覆盖」——但覆盖永远不会发生)。
对照:`AccountingStatus`/`EngineCumulative` 在 `handlers.go:745/:761/:778` 是**直接调用** hub 方法(不经断言),所以那些字段正常。

### 结论
采集器侧零改动;需要 handlers.go 两行改动(§五)。改后 `adaptive_secs` 即显示真实阶梯(3/30/120 或回退节奏)。

---

## 二、last_delta_requests(通道 A 最近一次增量请求数)

### 现象
`usage/status` 的 `channel_a.last_delta_requests` 恒为 null(Phase 3.5 标记为占位字段)。

### 采集器侧接线早已完整(本轮核验,无需改动)
- 字段:`basalt/collector.go:274-275` —— `chALastDeltaAt int64`(最近一次 applied delta 的 unix ms,0=无)、
  `chALastDeltaReqs *int64`(**nil = 从未 applied → JSON null**,即「首个 delta 之前为 null」的正确 null 语义);
- 赋值:`basalt/channela.go:86-101` chATick outcome 处理 —— `Applied` → `chALastDeltaReqs = &ΔRequests` + `chALastDeltaAt`
  (:89-90);`CounterReset`/`FirstObservation` 只刷新 `chALastDeltaAt`(:95/:98,无 delta 可报);
- 接线:`basalt/status.go:103-104`;
- 单测已钉死 null 语义:`basalt/channela_test.go:138-139`(首观测后仍 nil)、`:182-183`(applied 后 = ΔRequests)、
  `:311-312`(db==nil → nil)、`:374-375`/`:389-390`(delta 前 nil → 后 =3)。

### 根因(API 恒 null)
与 §一同一个 bug:`handlers.go:781` 断言 `channelAStatusProvider`(单返回值,`handlers.go:670-672`)对 hub 的
`(st, ok bool)` 签名(`collector.go:378-384`)恒 false → 永远走 `fallbackChannelAStatus`(`handlers.go:827-845`),
fallback 只填 `Enabled`/`LastDeltaAt`(取检查点 UpdatedAt)/`GapCount`,**从不设置 `LastDeltaRequests`** → 恒 null。

### 结论
采集器侧零改动;handlers.go 改后(§五)`last_delta_requests` 即显示最近一次成功 applied delta 的请求数,首 delta 前为 null。

---

## 三、cache_hit_rate > 1:根因 + 修复(本轮)

### 3.1 Phase 3.5 回顾(现象与主因)
真实环境 `summary?range=today` 曾返回 `cache_hit_rate ≈ 1.656`;对账通道 A `cached=236,083,929` vs 通道 B
`cached=135,985,810`(A 虚高 ~100M),而 `input`/`requests` 两通道精确一致;引擎实测 `reused/prompt ≈ 0.944`。
主因(Phase 3.5 已修,见 DELIVERY §二):`writeCheckpointLocked` 全行 `SetCheckpoint` 只填 seq/requests/prompt,
把通道 A 的 v3 基线列**每 tick 清零** → 引擎全量 cached/written 被当作 delta 重复计入。修复为 Get→只改 owned 列→Set;
历史残留用一次性 `RefreshDailyUsage(["2026-12-28"])` 重建清除。**修复后实测 0.9572/0.945,全程 ≤ 1。**

### 3.2 本轮追查:聚合层(summary/daily 计算)无罪
任务书怀疑的三类候选(窗口错位 / reused-vs-cached 字段错配 / join 或窗口 bug)逐一排除:
- **计算点只有三处,全部是同一行集上的 Σcached/Σinput**:`storage/sqlite.go:481-482`(`AggTotals.CacheHitRate`,
  Σinput==0 → nil)、`storage/sqlite.go:720-723`(daily 列表逐行 rate,input==0 → nil)、`handlers.go:339/:351`
  (summary 消费同一聚合)。无跨窗口拼接、无 join、无二次聚合。
- **逐行不变量 cached ≤ input 在所有写入方成立**:通道 B upsert 路径、`RefreshDailyUsage` 重建路径、通道 A applied
  路径(`storage/channela.go:503+` `applyChannelADailyTx`,prefill = clamp(prompt−cached) 同式入账)。
- **字段映射一致**:引擎 `reused` = 通道 A `Cached` = `daily_usage.cached_tokens`
  (`basalt/status.go:82-86` 与 COUNTER-MATRIX §C 同口径),不存在 reused/cached 混用。
- **结论**:> 1 不是聚合算错,而是**上游 daily 行数据被污染**——通道 A 的 delta 制造了不存在的 cached 质量。
  污染有两个残余代码洞(3.3),本轮修复。

### 3.3 残余代码洞 ×2(本轮修复)

#### 洞 (b):NULL 基线升级过渡(每实例一次,任何 v2→v3 升级库必现)
- **根因链**:v2→v3 迁移给 `collector_checkpoints` 加 v3 列时**可空、无默认值**(`storage/phase3.go:112-115`);
  升级前写入的检查点行 v3 列保持 NULL。`getCheckpointOn` 用 `COALESCE(...,0)` 读取(`storage/phase3.go:543-549`),
  把「从未观测」读成「观测到 0」→ 升级后首个 tick 把引擎**全实例生命周期**的 cached/written/prompt_ms/decode_ms
  当作一个 delta 灌入 daily_usage → cached ≫ input → rate > 1。这正是 2026-12-28 那行 1.656 的组成成分之一
  (与清零 bug 主因叠加;本开发库在 3.5 升级时已触发过一次,被一次性重建掩盖——当前库检查点行 v3 列已全非 NULL,实测核验见 3.5)。
- **修复(Option B:部分差量保持)**:`storage/channela.go:234-251` —— 新增 `channelABaselineUnsetOn`
  (`storage/channela.go:411`,单查一行判 v3 列是否含 NULL);含 NULL 时,**4 个 v3 列基线 := 当前采样值**
  (该窗口 Δ=0:未知质量少计、绝不伪造),而 **v2 两列(requests/prompt)照常应用真实 delta**
  (它们由通道 B 每次 flush 前进,是新鲜有效基线——`writeCheckpointLocked` 一直在填)。损失有界于**单个升级窗口**
  (v2 基线最多一个 flush 旧),与 monitor_restart gap 同属「如实记账」类;下一 tick 起对全观测基线做差。
- **设计取舍**:Option A(NULL → 全量重基线、什么都不应用)被否——它会丢弃真实 Δrequests/Δprompt,且与既有钉板
  `TestMigrationKeepsUserDBIntact`(语义:v2 行按 v3-as-0 应用 delta)冲突;Option B 保留该钉板的「applied」语义,
  只堵住伪造部分。

#### 洞 (c):writeCheckpointLocked 错误路径(瞬态错误即可复活 Phase 3.5 主因形态)
- **根因链**:旧代码把 `GetCheckpoint` 的**任何**错误当「无行」→ 零基线 → 全行 `SetCheckpoint` 把 v3 列覆盖为 0 →
  下一 tick 全量 cached 重演。一次 `SQLITE_BUSY` 就够触发。
- **修复**:`basalt/accounting.go:204-219` —— 仅 `errors.Is(err, sql.ErrNoRows)` → 零基线(首观测语义);
  其他错误 → 记日志并**跳过本次写入**(下次 flush 重读重写,绝不覆盖)。读-改-写保留 v3 列的逻辑不变
  (`basalt/accounting.go:220-227`)。

#### 修复后的状态空间( principled )
- NULL 基线 = 从未观测 → 保持(不伪造);
- 显式 0 = 真实观测到的 0(首观测,或 `advanceCheckpointTx` 全列前进)→ 信任;
- 不存在第三种状态:洞 (c) 修复后,瞬态错误不再制造显式 0;迁移产生的 NULL 由洞 (b) 修复承接。

### 3.4 测试与验证
- **新增** `TestChannelAPre35NullBaselineRebases`(`storage/phase35_test.go:460-542`):raw SQL 植入 pre-3.5 行
  (v3 列 NULL,迁移同款形状)→ 首采样 {110 req, 1500 prompt, 900 cached, …} → **applied**;daily 行钉死
  req10/in500/cached0(**修复前形态:cached 900 / in 500 = 1.8 > 1**,断言 `:511`);次采样正常做差
  (req15/in1000/cached400,cached ≤ input 断言 `:542`,prefill 600 累计);`LastRequestIDSeq` 保留、基线前进、无 gap。
- **更新** `TestMigrationKeepsUserDBIntact` 为 Option B 语义(v2 行:真实 Δrequests/Δprompt 应用,v3 未知量保持;
  daily 钉死 req50/in1000/out0/cached0,prefill 1000)。
- 既有钉板继续通过:`storage/sqlite_test.go:535`(公式 Σ/Σ、空 → nil)、`api/phase35_test.go:117-121`(summary rate)。
- **活库只读核验**(2026-12-29,monitor.db):`daily_usage` 无 cached>input 行(命中率 0.9448/0.9471);
  `usage_hourly`/`request_log` 同查 0 行;当前检查点行 v3 列全非 NULL;`usage_gaps` 7 条 monitor_restart、
  无 counter_reset/unattributed —— Phase 3.5 修复在生产生效;本轮两洞属代码级残余风险(洞 b 在本库升级时已触发过,
  被一次性重建掩盖;洞 c 随时可能被瞬态错误触发)。

---

## 四、--totals-file 调查(只读;lapilli 未改动)

### 4.1 结论:引擎支持,而且「默认开启」——Phase 3.5 表述应修正为「当前部署未启用」
- **flag 存在**:`lapilli/data/flags.toml:675-677`(`--totals-file PATH`);help 原文:默认
  `<config>.totals.json`(config 旁),多模型 `<config>.totals.<model>.json`,`none`/`off` 关闭。
- **路径解析**:`lapilli/serve/totals.py:21-39` `totals_path_of` —— 显式 given → given;`none`/`off` → 关;
  **无 config → 关**;有 config → `<config 词干>.totals.json`。多模型 per-model 文件 + 撞车 → `ModelError`
  (`serve/server.py:1226-1228`)。即:**持久化在有 config 文件时自动开启**,显式 flag 优先。
- **当前部署取证(无持久化,确认)**:`lapilli/start-qwen4-35b-a3b-fp4.bat:10-34` 全文无 `--totals-file`/`--config`;
  `audit-phase3-basalt.md:35/:85`(进程命令行取证 + 全盘 `*.totals.json` 零命中);活库实例 ID
  `1798449542-1c40dc310a-1798449542` 的 since==started(= 进程启动时刻,无存档回拨痕迹)。→ `totals_path_of` 返回 None。
- **勘误**:`audit-phase3-basalt.md:85` 称「`requests_done` 永不持久化(`service_core.py:445`)」——与当前源码不符:
  `_save_totals` 写入 requests(`service_core.py:520`),`load_totals` 恢复 `requests_done`(`service_core.py:499-500`);
  `PHASE3.5-MONITOR-LIST-RESEARCH.md:202` 的表述正确。审计原话仅在「未配置文件」的情形下成立(该情形下确实归零)。

### 4.2 机制(当前源码,逐点)
- **写**:每个请求完成后(`serve/service_finish.py:109` → `_save_totals`,`serve/service_core.py:514-531`),
  原子写 temp+`os.replace`(`totals.py:78-99`);`OSError` → `_totals_broken` 类级 latch:警告一次后静默降级
  (`service_core.py:482/:528-531`),不影响服务。
- **读**:启动时 `load_totals`(`service_core.py:484-512`):加性合并 `totals_add_saved`(`totals.py:64-75`,
  只加有限数;`since` 回拨到存档旧值 → 打印窗口覆盖所有启动);文件缺失/损坏 → `{}` 视为首启(`totals.py:42-52`);
  CLI 定价优先于文件(`service_core.py:502-512`)。
- **重置**:`POST /api/totals-reset` → 文件改名 `.prev.json` + 清零(`serve/handler.py:1211-1224`、`totals.py:102-110`)。
- **r_NNNN 明细 id 跨重启延续**:`service_finish.py:129` `id=f"r_{requests_done:04d}"`,requests_done 被恢复 → id 连续。

### 4.3 启用后改变什么(对 TokenMonitor 的影响)
- **引擎侧**:重启后六计数器(requests/prompt/reused/written/prompt_ms/decode_ms)+ 定价字段加性恢复,`since` 回拨
  → 引擎累计视图(`/metrics totals`、UI「引擎累计」)跨重启连续;成本窗口覆盖全历史。
- **监控侧(零代码改动)**:实例 ID = `<since>-<commit>-<started>`(`basalt/accounting.go` InstanceID)——`started` 段
  必新 → **实例 ID 依然变化** → 通道 A 行为不变:新检查点行 + first_observation + engine_restart gap,不回减。
  `PHASE3.5-COUNTER-MATRIX.md:188` 已核验「实例 ID 逻辑已兼容 since 回拨」。
- **daily_usage**:加性台账两种情形都不受影响;基线→崩溃窗口(B1→crash)在两种情形下都不被通道 A 应用
  (first_observation 不应用任何质量),同样可由 request_log 经 `RefreshDailyUsage` 恢复。
- **残余边界**(启用后仍在):停机窗口内的请求不可观测(引擎没在跑)——如实记 gap。启用把
  「服务重启全归零」降级为「**明细丢失、计数存活**」(COUNTER-MATRIX:188)——这是把通道 A 断档面收窄到零的
  **唯一引擎侧手段**。

### 4.4 建议
**建议启用**。当前部署无 `--config`,默认路径机制不生效,需在启动脚本显式加 flag,例如在
`start-qwen4-35b-a3b-fp4.bat` 追加:
```
--totals-file "C:\Users\mixiaobu\Desktop\ai\lapilli\qwen4-35b-a3b.totals.json"
```
(或创建 config 文件改用默认路径;多模型部署用 per-model 文件,注意撞车改名。)
风险极低:原子写(无损坏窗口)、损坏文件 = 首启(安全降级)、写盘失败仅警告一次并维持现状。
本调查全程只读,未改 lapilli 任何文件。

---

## 五、需要 lead 的改动(handlers.go,非本代理所有权)

`handlers.go:781-790`:把类型断言改为直接调用 hub 方法(hub 方法本就是 `(T, bool)` 签名,且 `AccountingStatus`
在 :778 已是这个用法):

```go
if st, ok := h.deps.Hub.ChannelAStatus(); ok {
	resp.ChannelA = st
} else {
	resp.ChannelA = h.fallbackChannelAStatus(db, ec, gaps)
}
if st, ok := h.deps.Hub.ChannelBStatus(); ok {
	resp.ChannelB = st
} else {
	resp.ChannelB = h.fallbackChannelBStatus(ec, accOK, connected, lastPollAt)
}
```

本地接口 `channelAStatusProvider`/`channelBStatusProvider`(`handlers.go:665-674`)改后无引用(全仓仅 :781/:786 两处
使用,已核验),可一并删除。**无需其他改动**:采集器侧两个字段早已接线且有单测(§一、§二),改完
`last_delta_requests`/`adaptive_secs` 即从占位值变为权威值。

---

## 六、红线遵守
- 未改 `handlers.go`、`model/types.go`、lapilli 引擎、basalt/storage 之外的任何生产代码。
- 改动面:`basalt/accounting.go`(洞 c)、`storage/channela.go`(洞 b)、`storage/phase35_test.go`(测试)、本文。
- 活库只读(仅 SELECT 核验);未调用 `totals-reset`;未重启引擎/监控。