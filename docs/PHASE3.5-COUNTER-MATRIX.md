# Phase 3.5 累计计数器能力矩阵(Counter Capability Matrix)

> 作者:stats-audit(Phase 3.5 计数器能力审计)
> 日期:2026-12-28
> 审计对象:Basalt 0.10.0 / Lapilli 0.17.0,引擎自报 commit `1c40dc310a`(`/metrics` → `engine.commit`,实测)
> 本文档只读审计产出,未修改 TokenMonitor 任何代码,未对引擎做任何写操作(无 POST/重启/推理请求)。

## 0. 数据源与方法

| 数据源 | 位置 | 说明 |
| --- | --- | --- |
| Lapilli 源码 | `C:\Users\mixiaobu\Desktop\ai\lapilli`(任务书所写 `lapilli-v100` 不存在,`ai\` 下唯一 lapilli* 目录即此;非 git 检出,无 `.git`,以引擎自报 commit 对齐版本) | 重点:`serve/service_finish.py`、`serve/service_core.py`、`serve/totals.py`、`serve/handler.py`、`serve/router_status.py`、`serve/prometheus.py`、`serve/monitor.py`、`serve/engine/console.py`、`serve/engine/process.py`、`serve/service_load.py`、`docs/metrics.md` |
| 本机活引擎 | `http://127.0.0.1:9091`,只读 GET | 实测快照时间 2026-12-28 21:10(+08:00)。探测端点:`/metrics`(含 `?format=prometheus`)、`/api/monitor`、`/dashboard`、`/v1/status`、`/health`、`/status`、`/props`、`/v1/models` |
| 已有文档 | `TokenMonitor/docs/audit-phase3-basalt.md`(C1-C12/O1/Q1-Q7)、`TokenMonitor/docs/PHASE3-ACCOUNTING-FREEZE.md`(§2 十四条、§4、§12)、`TokenMonitor/docs/basalt-adapter.md` | 交叉验证,不重复造结论;本文引用处标注 |

活引擎实测基线(2026-12-28 21:10 快照,单模型 `Qwen4-35B-A3B UD-Q8_K_XL-DQ8`,Tesla V100-PCIE-32GB,3 slots):

- 服务启动 `v1_status.started` = `totals.since` = 1798449542(17:19:02),`uptime_s`=13862(~3.85h);引擎进程 `gaps.engine_start`=1798449597.87(17:19:57,晚于服务 55s)。
- `totals`:requests=623→627(探测期间递增)、prompt=55,879,826→56,204,277、reused=53,563,048→53,866,845、written=695,834→702,577、prompt_ms=870,332.1、decode_ms=7,172,929.2;cost 五项全 0(未配置定价)。
- **无 totals 文件**:`totals.since == started` 且全盘无 `*.totals.json`(Phase 3 审计全盘搜索零命中,本次复核仍成立)→ 当前计数器纯内存,服务重启即归零。
- `/v1/status` `activity.requests`=624,同期 `totals.requests`=623、1 条在途 → 再次实锤 C8(activity.requests = totals.requests + busy,`service_status.py:383`)。

**对任务书两处表述的更正**(以源码/实测为准):

1. 「请求明细只能拿到最近 256 条」与源码不符:`/metrics` 的 `requests[]` 环 = **12 条**(`service_core.py:49` `REQUESTS_SHOWN=12`,`service_status.py` metrics 切片);`/api/monitor` 环 = **100 条/模型**(`monitor.py:17` `RECORDS = 100`,实测恰 100 条)。Phase 3 审计文档亦按 12/100 记载,「256」疑为笔误。
2. Phase 3 的「943 条引擎请求仅 136 条入库」分解为:777 条在监控开启(14:34)之前 + 30 条被 100 条环逐出 + 1 条竞态(见 `audit-phase3-basalt.md` 环形丢失量化),并非 777 条全被环缓冲逐出。

---

## 1. 累计计数器能力矩阵

通用前提(适用于所有 totals 行):**统计范围**均为「进入过引擎(`st["busy"]=True`)且完成 settle 的请求」——引擎前失败(4xx、队列拒绝 429/503、解析错误)**不计数**(`service_finish.py:57` `if st.get("busy"):`,Phase 3 C12);**更新时机**均为请求完成时(finally 块 settle,非开始时);**重置条件**均为:服务进程重启且无 totals 文件(当前即此情形)或 `POST /api/totals-reset`;引擎进程重启/模型换出**不**重置。

| 指标名称 | 接口 | 实际字段路径 | 统计范围 | 更新时机 | 重置条件 | 可靠性 | 断档恢复支持 | 能否独立支持每日统计 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 累计请求数 | GET /metrics | `totals.requests` | 进引擎且完成 settle 的请求(含 cancel/disconnect/error);不含引擎前失败 | 完成时 +1(`service_finish.py:105`) | 服务重启(无文件)归零;`/api/totals-reset` 归零;引擎重启保留 | 高(进程内单调);跨服务重启不可靠 | 实例 ID(`<since>-<commit>-<started>`)检测重启;重启后归零→重置基线记 gap,断档期丢失 | **能**(仅引擎准入请求口径;成功/失败需配 Prometheus 分桶拆分) |
| 输入 Token | GET /metrics | `totals.prompt` | 同上;含缓存复用部分;取消请求按已读部分计(`service_finish.py:103` `prompt_tokens_seen`) | 完成时 +=(`service_finish.py:106-108`) | 同上 | 高 | 同上 | **能** |
| 输出 Token | GET /metrics | `totals.written` | 同上;n=接受草稿后的输出 token,多 pass 累计(`service_finish.py:61-62`) | 完成时 +=(`service_finish.py:106-108`) | 同上 | 高;O1 结论在 0.10.0 仍成立(见 §3.5) | 同上 | **能** |
| 缓存复用 Token | GET /metrics | `totals.reused` | 引擎 DONE 行 `reused`,封顶 len(ids)(`service_raw.py:213-215`) | 完成时 +=(`service_finish.py:106-108`) | 同上 | 高;恒有 prompt⊇reused(冻结规则 1) | 同上 | **能** |
| 实际 Prefill Token | GET /metrics | **无直接字段**;派生 = `totals.prompt − totals.reused` | 同上 | 随 prompt/reused 完成时更新 | 同上 | 高(派生,受规则 1 保证非负) | 同上 | **能**(派生) |
| 取消请求数 | GET /metrics?format=prometheus | `basalt_requests_finished_total{finished_reason="cancel"}` | 进引擎后被取消的请求;排队中取消**不**计(busy=False) | 完成时(`service_finish.py:116-124` prom.record 按 finish 分桶) | 服务重启归零(PromStats 内存态);引擎重启保留 | 中;**仅非零序列导出**(`prometheus.py:292-295`),0 值序列不存在,需按「序列缺失=0」处理 | 同 totals;实测本进程当前无 cancel 序列(=0) | 部分(可给取消增量,但 JSON totals 无分桶,须双端点) |
| 错误请求数 | GET /metrics?format=prometheus | `basalt_requests_finished_total{finished_reason="error"}`(+`{disconnect}` 单列;引擎 `room` 已并入 error) | 进引擎后出错的请求;引擎前 4xx 不计(C12) | 完成时 | 同上 | 中;同上仅非零导出;KV admit/grow 拒绝另有 `basalt_kv_refused_total{reason}`(`prometheus.py:262-265`) | 同上 | 部分(同上) |
| 模型级总量 | GET /metrics?model=NAME | `totals.*`(每 service 一份,`service_core.py:446`) | 该模型的进引擎请求 | 完成时 | 同上;多模型 totals 文件各自独立(`totals.py:33-39` `totals_path_for_model`) | 高 | 每模型独立实例 ID 检测 | **能**(须逐模型轮询;`handler.py:710` `?model=` 参数) |
| 引擎级总量 | 无单一端点 | 采集器对每模型 `/metrics?model=` 自行求和 | 全部模型 | — | — | 高(求和后);**注意**:/metrics 不带 `?model=` 只返回 shown 单模型,`combined` 只附加 `live.models`/`loaded_requests`,**不**合计 totals(`router_status.py:33-99`) | 每模型独立 | 能(派生,依赖逐模型轮询不遗漏新增模型) |
| (补充)prompt/decode 耗时 | GET /metrics | `totals.prompt_ms`、`totals.decode_ms` | 同 totals | 完成时 +=(`service_finish.py:106-108`) | 同上 | 高 | 同上 | 能(加权平均 tok/s = Σwritten/Σdecode,冻结 §3.3) |
| (补充)草稿 token | GET /metrics?format=prometheus | `basalt_draft_tokens_total` / `basalt_draft_tokens_accepted_total` | 进引擎请求 | 完成时(`service_finish.py:116-124`) | 服务重启归零 | 中 | 同上 | 能(接受率=accepted/offered) |
| (补充)抢占次数 | GET /metrics?format=prometheus | `basalt_preemptions_total`(**引擎侧**,「since the engine started」,`docs/metrics.md:29`) | 引擎进程生命周期 | 引擎运行时 | **引擎重启归零**(与 totals 不同!) | 中 | 需以 `gaps.engine_start` 检测引擎重启 | 能(但口径随引擎重启断档) |
| (补充)队列/KV 拒绝 | GET /metrics?format=prometheus | `basalt_queue_refused_total{full\|timeout}`、`basalt_kv_refused_total{admit\|grow}`(`prometheus.py:262-265`、`:539-543`) | 被拒绝的请求(**不进 totals.requests**) | 拒绝时 | 服务重启归零 | 中 | 同上 | 能(补齐 C12 盲区的唯一途径) |

矩阵结论:**token 四维(请求数/输入/输出/复用)+ 派生 prefill + 耗时,Channel A 可完整重建;取消/错误分桶必须借 Prometheus 端点;引擎前失败(4xx/队列拒绝)两个通道都不进 totals,只能靠 Prometheus 拒绝计数器或 Channel B 明细兜底。**

---

## 2. 十个问题的回答

### Q1 计数器是否单调递增?
**进程内单调递增,跨服务重启不保证。**
- 源码:累加只此一处,全部 `+=`/`+1`,无任何回减路径——`service_finish.py:105`(`requests_done += 1`)、`service_finish.py:106-108`(totals 五项 +=)。
- 例外一:`POST /api/totals-reset` 主动归零(`handler.py:1211-1224`:五项计数清零 + `requests_done=0` + `totals_since=time.time()`,旧文件转 `.prev.json` `totals.py:102-110`)。**当前引擎无 totals 文件配置,此端点会返回 400 "no totals file configured"**(`handler.py:1211-1224` 前置检查;源码推断,遵守红线未实发 POST)。
- 例外二:服务进程重启且无 totals 文件 → 全归零(`totals.py:3-6` 模块注释:「The counts ... live only in the process, so a restart loses them」)。
- 实测:探测期间 623→627 只增不减;Phase 3 旧进程 1056@15:59 与现进程(17:19 起)对比证明发生过重启归零(`audit-phase3-basalt.md` C 系列)。
- 对账建议(沿用冻结 §4.3):delta<0 一律记 gap(counter_reset),绝不回减。

### Q2 是否包含所有请求(含失败/取消)?
**不含所有请求。只含「进过引擎」的请求。**
- 源码:`_settle_request` 仅在 `st.get("busy")` 为真时结算(`service_finish.py:57`);chat 路径 finally 无条件调 settle(`service.py:582-590`),raw 路径同(`service_raw.py:226-238`)。
- 计入:cancel(`service.py:574-575`)、disconnect(GeneratorExit,`service.py:579-580`)、引擎 error(含 room→error、QUIT,`service.py:576-578` 及 `service_raw.py:205-212`)、length、stop——**取消/断开的请求按部分量计入**:prompt 按已读部分(`service_finish.py:103` `prompt_tokens_seen`,注释「less than len(ids) when cancelled mid-read」),output 按已生成 n。
- 不计入:引擎前 4xx/解析错误、队列拒绝 429/503、排队中取消(busy 未置位)。Phase 3 C12 已实锤。
- 实测:本进程 627 条全部 finish=stop(环内 12 条实测),cancel/disconnect/error 序列在 Prometheus 中不存在(仅非零导出)。

### Q3 是否仅在请求完成时更新(还是开始时)?
**仅在完成时(settle)更新,开始时不更新。**
- 源码:所有累加都在 `_finish_request`(`service_finish.py:88-150`),由 finally 块触发(`service.py:582-590`、`service_raw.py:226-238`);在途请求只出现在 `live`/`/status`/`slots` 活动区,不进 totals。
- 实测:快照时 `totals.requests`=623 而 `activity.requests`=624(差值=1 条在途,`service_status.py:383` `requests_done + busy`);探测两分钟内 623→627 呈阶跃。
- **每日统计含义**:计数器增量落在「完成时刻」。跨午夜的长请求,Channel A 记在完成日,而冻结 §3.2 规定明细归开始日(`requests[].time`=started,`service_finish.py:97`、`:130`)——两通道在午夜边界会有小幅归属差异,须在文档中声明口径。

### Q4 是否覆盖所有 API 协议?
**覆盖全部会触发推理的协议;不覆盖非推理端点。**
- 源码:chat/completions 走 `service.py`(settle),anthropic `/v1/messages`、openai `/v1/responses` 同一 service 路径;raw `/v1/completions` 与 kobold `/api/v1/generate`、`/api/extra/generate/stream` 走 `service_raw.py:233`(直接 `_finish_request`,同一累加逻辑;路由见 `handler_raw.py:221-226`、`handler.py:1299`)。`/v1/status` 自报 dialects=[chat/completions, messages, responses](实测)。
- `/v1/embeddings` 属未实现族,501 拒绝,永不计数(`handler.py:58-63` `NOT_IMPLEMENTED_FAMILIES`;serve 目录内 "embeddings" 均指图像嵌入文件,非 API)。`/tokenize`、`/detokenize`、`/apply-template`、`/v1/messages/count_tokens` 不进引擎,不计数。
- **Channel B 的协议盲区**:`monitor.begin` 只对 chat/messages/responses 三协议挂钩(`handler.py:1283-1284`)——raw/kobold 请求进 totals(Channel A 可见)但**不进 /api/monitor 明细**(Channel B 不可见)。
- 实测:环内 12 条 path 均为 /v1/chat/completions;`/api/monitor` 100 条同样只有 chat/messages/responses。

### Q5 是否覆盖多个模型?模型级 vs 引擎级怎么取?
**totals 是 per-model(per-service)的,不存在引擎级合计端点。**
- 源码:每个 service 一套独立计数(`service_core.py:445-446`);`/metrics` 不带 `?model=` 返回 shown(默认)单模型(`handler.py:706-735`,`:710` 解析 `?model=`);pool 模式下 `combined` 仅附加 `live.models` 与 `loaded_requests`(每模型最近 12 条,带 model 字段),**totals 不合计**(`router_status.py:33-99`、`:109-113`)。多模型 totals 文件按模型名分文件(`totals.py:33-39`)。Prometheus 每条序列带 `model_name` 标签(`prometheus.py` prom_entries `:114-125`;`docs/metrics.md:5-6`「Every per-model metric carries model_name」)。
- 取法:模型级=`GET /metrics?model=NAME`;引擎级=采集器枚举模型(`/v1/models` 实测返回 models 列表)后逐模型轮询求和。**新增模型会被自动纳入枚举,但漏轮询即漏计数。**
- 实测:本机当前仅 1 个模型(单模型部署,多模型路径只能源码论证)。
- **r_NNNN 冲突**:requests_done 每模型独立 → 不同模型都会出现 r_0001,`/metrics` 的 requests[] 又无 model 字段,故 r_id 不能做跨模型全局键(Channel B 的 uuid4 id 同理只在单模型环内唯一)。

### Q6 主动重置(/api/totals-reset)后是否归零?
**是(有 totals 文件时)。**
- 源码:`handler.py:1211-1224`:无 totals_path → 400 "no totals file configured";有 → totals 五项 + `requests_done` 清零、`totals_since=time.time()`、立即 `_save_totals()`;旧文件原子转 `.prev.json`(`totals.py:102-110`)。**不清** history(deque 500)、best、monitor 环——重置后 requests[] 仍显示旧 id 条目,采集器不得据此推断计数器未重置。
- 当前引擎无 totals 文件 → 该端点实际会 400(源码推断,未实发)。
- 冻结 §2 规则 9 依旧适用:严禁监控侧主动调它;若人工调了,采集器以 delta<0 检测并记 gap(counter_reset)。

### Q7 模型重载(hot reload)后是否重置?
**totals 不重置;gaps 与 best 重置。**
- 源码:引擎原地重启 `service_load.py:143` `self.engine.restart(tries=...)` → `engine/process.py:655-658` → `_start()` 内 `self.gen += 1`(`engine/process.py:472`);service 对象(含 accounting/totals/requests_done/history/monitor)全程存活。模型换出/休眠/逐出只动引擎:`swap_out`(`service_load.py:493-500`)、`park`(`:502-508`)、`evict`(`:525-530`),均不碰计数。
- 连带效果:engine.gen 变化 → `_drop_stale_best` 清空 best(`service_status.py:316-321`);新引擎进程 → 新 console → gaps 归零、`engine_start` 更新(`engine/console.py:293-310`,首条 XGAP 前返回 None)。
- 实测旁证:本进程 `totals.since`(17:19:02)早于 `gaps.engine_start`(17:19:57)55s——服务先起、引擎后加载,两者生命周期独立。

### Q8 引擎重启后是否重置?
**分两层:**
- **引擎进程重启(崩溃/重载/换模型)**:totals/requests_done/history/monitor 全保留(server 内存);gaps 归零(engine_start 变)、best 清空。实测:Phase 3 期间旧进程 gaps.decode_tokens=1,811,368 与现进程 602,715 各自独立累计(`audit-phase3-basalt.md`)。
- **服务进程重启**:无 totals 文件(当前情形)→ 全归零,totals.since/started 更新为新的,requests[] 从 r_0001 重来,history/monitor 清空;有 totals 文件 → 计数按文件**加性恢复**(`totals.py:64-75` `totals_add_saved`,since 取更早值),`requests_done` 亦从文件恢复(`service_core.py:499-500`),r_id 续号;但 history/best/monitor/requests[] 不持久,仍丢失。
- 实测:Phase 3 旧进程 totals.requests=1056@15:59 → 现进程(17:19:02 起)从 0 累计至今 627,且 `since==started` → 今天确实发生过一次服务重启且无文件恢复。
- **采集器对策**(冻结 §4.2):以 `totals.since`/`started`/`gaps.engine_start` 三锚点检测重启(Phase 3 实例 ID 方案),重启后把当前 totals 设为新基线、断档期记 gap,不做跨重启 delta。

### Q9 是否包含缓存命中(cached/reused)?
**包含,独立字段 `totals.reused`。**
- 源码:`service_finish.py:106-108` 中 `("reused", last.get("reused") or 0)`;reused 来自引擎 DONE 行,封顶 prompt 长度(`service_raw.py:213-215` `min(int(run_last["reused"]), len(ids))`)。Prometheus `basalt_prefix_cache_hit_tokens_total` ≡ `totals.reused`、`basalt_prefix_cache_query_tokens_total` ≡ `totals.prompt`(`prometheus.py:289-290`)。
- 实测:reused=53,866,845 / prompt=56,204,277 ≈ 95.9% 命中率;两 prom 序列与 JSON 完全一致;环内单条 hit_rate=0.976(r_0623:reused 61,176 / prompt 61,534)。
- 派生:实际 prefill = prompt − reused(冻结规则 1 保证非负)。

### Q10 是否包含取消/中断的请求?
**进过引擎的取消/断开/中断都包含;排队中取消不包含。**
- 源码:finally 无条件 settle(`service.py:582-590`);cancel 判定 `cancel.is_set()`→finish="cancel"(`service.py:574-575`);客户端断开 GeneratorExit→"disconnect"(`service.py:579-580`);引擎死亡→"error"(`service.py:576-578`);部分量计入(`service_finish.py:103` 部分 prompt、n=已生成)。排队中取消:busy 未置位,`service_finish.py:57` 直接跳过——`docs/metrics.md:17` 亦证「a request that never started (cancelled while it waited) has no sample」。
- 实测:本进程暂无 cancel/disconnect 序列(Prometheus 仅导出非零);Phase 3 旧进程曾有 `{cancel:2, disconnect:3}`(`audit-phase3-basalt.md` A.6)。
- 含义:`totals.requests` 增量 = 完成口径(含取消/断开),≠「成功完成数」;成功数须用 Prometheus 分桶或 Channel B 明细扣除。

---

## 3. 额外发现

### 3.1 totals 是 per-model 还是全局?
**per-model(per-service)。** 见 Q5。多模型场景:逐模型 `/metrics?model=` 轮询 + 采集器求和;每模型独立 totals 文件(若配置)、独立实例 ID、独立 r_id 空间。`/metrics` 默认响应只反映 shown 模型,多模型下**不能用默认响应代表引擎总量**(`router_status.py:33-99`)。

### 3.2 /dashboard 返回什么?
**纯 HTML 页面,无额外计数。** 实测 200,`text/html`,7,929 字节(单页应用壳,数据来自 JS 轮询 /metrics 等)。`/api-monitor` 同为 HTML。无计数价值。

### 3.3 requests[] 的 status 取值与分桶
- `/metrics` `requests[]`(12 条环)字段(实测 r_0616–r_0627):`id, path, slot, time, duration_s, finish, prompt_tokens, reused, output_tokens, prompt_ms, decode_tok_s, hit_rate, pcie_share, ssd_share, drafts_offered, drafts_accepted, ttft_s, draft_len`。**无 model 字段、无完成时间戳**(仅 time=开始时刻 + duration_s,0.1s 精度,`service_finish.py:130`)。
- `finish` 词表:`stop`(`service.py:312` 等)、`length`(引擎 cap)、`cancel`(`:574-575`)、`error`(含 room 并入、QUIT、GrammarError)、`disconnect`(`:579-580`);`room` 在服务层归 error(冻结 §2 规则外,Phase 3 C11)。
- `/api/monitor`(100 条/模型环)用 `state` 而非 finish:`queued`(`monitor.py:143`)、`generating`(`:332`)、`completed`(`:211`)、`error`(`:355`);**无 cancelled 态**——取消归入 completed(有 usage)或 error。实测窗口内仅 observed completed/generating。字段含 `id(uuid4 hex12), path, model(内部 slug), started_at, finished_at, usage{prompt/completion/total_tokens, cached_tokens, reasoning_tokens}, timings{15 键}, wallclock_s, first_token_s, error, http_status, *_truncated`。顶层键:`requests, in_flight, capacity`。
- **计数器不按 status 分桶**:JSON totals 只有 5 个总量;分桶只存在于 Prometheus `basalt_requests_finished_total{finished_reason}`(`prometheus.py:292-295`,仅非零序列导出;PromStats 分桶逻辑 `prometheus.py:69`)。
- 两环 id 空间不连通:requests[]=`r_NNNN`(服务级序号),/api/monitor=uuid4 hex12(Phase 3 已证)。

### 3.4 gaps 区段字段与 totals 的关系
- `gaps` 来自引擎进程 console(`engine/console.py:293-310`),每引擎进程一份;`enabled:false`(实测)不影响 `decode_busy_s`/`decode_tokens` 出数。
- **口径**:`decode_busy_s`/`decode_tokens` 只覆盖 decode windows——不含 prompt 读取、不含 solo 请求首窗(`engine/console.py:12-17` XGAP 文档注释);`totals.written` 是服务端对已结算请求 n 的求和。
- **实测验证(0.10.0 仍成立)**:本进程 `gaps.decode_tokens`=696,689 vs `totals.written`=695,834,gaps 高 855(+0.12%);Phase 3 旧进程 1,811,368 vs 1,804,221(+0.4%)。两次独立观测均 gaps ≥ written,差值 <0.5%,方向一致——**记账以 written 为准**(Phase 3 Q2 结论细化:gaps 是引擎侧窗口口径,可作交叉校验上界;残差来源未完全文档化,疑似含未结算即夭折请求的窗口/窗口边界差异,不影响使用决策)。
- **生命周期不同**:gaps 随引擎重启归零(engine_start 变),written 跨引擎重启保留 → gaps 不可用于跨引擎重启的累计核算。
- `gaps.engine_start` 是引擎进程重启的检测锚点(冻结 §4.2 三锚点之一)。

### 3.5 「written = 输出 Token 累计」在 0.10.0 是否仍成立?
**成立(O1 复核通过)。**
- 源码:`service_finish.py:106-108` `("written", n)`,n=接受草稿后的输出 token 数;多 pass 累计(`:61-62`)。
- 实测:`basalt_generation_tokens_total`=702,577 与 `totals.written`=702,577 **精确相等**(`prometheus.py:288` 直接映射);环内单条 output_tokens 与 last_timings.predicted_n 一致(r_0623:483=483)。契约第 93 行「written=缓存写入」的错误维持 Phase 3 裁定(冻结 §12 已登记)。

### 3.6 r_NNNN 请求 id 行为
- 格式:`f"r_{account.requests_done:04d}"`(`service_finish.py:129`),settle 时按**递增后**的 requests_done 生成(实测 r_0627 对应第 627 条,与 prom finished_total{stop}=627 互证)。
- 进程内单调;**>9999 不进位不循环**,直接 r_10000、r_10001(`:04d` 是最小位宽,Python 格式化超长不截断)。
- 服务重启:无 totals 文件 → 回到 r_0001;有文件 → requests_done 从文件恢复(`service_core.py:499-500`),续号。
- 多模型:每模型独立 requests_done → **跨模型必然冲突**(都有 r_0001),且 requests[] 无 model 字段,r_id 不可做全局键。
- `/api/monitor` 的 uuid4 id 与 r_id 无映射(Phase 3 已证),Channel B 关联只能靠时间窗+path+token 数模糊匹配。

### 3.7 其他计数器(非任务矩阵要求,但影响核算完整性)
- `totals.conversation`(会话缓存):parked=41、bytes≈76GB、evictions=0、restored=60,748(实测)——会话缓存计数,与请求 totals 独立。
- `basalt_preemptions_total`/`basalt_preemption_seconds_total`:**引擎侧**「since the engine started」(`docs/metrics.md:29-30`),引擎重启归零——与 server 侧 totals 生命周期不同,混用会错。
- 高水位(peak)系列:server 启动以来最高值,「never reset; restart the server to start over. An engine that restarts, unloads or sleeps keeps them」(`docs/metrics.md:50-51`,`prometheus.py:94-96`)——可做并发上限审计,不可做日增量。
- `/v1/status` `activity.requests` = requests_done + busy(`service_status.py:383`),`in_flight` = busy + queued——**是仪表不是计数器**,只能用于 C8 对账,不能做增量核算基线。
- `/status`:最近一条请求的实时视图(busy/phase/generated/tail/run_windows 等,实测),无累计值。`/props`:静态配置(total_slots 等),无累计值。`/health`、`/v1/models`:健康/模型清单,无计数。

---

## 4. Channel A / Channel B 分工建议(给主代理)

### 4.1 Channel A(累计计数器增量)能可靠依赖的
1. **`totals.requests` / `totals.prompt` / `totals.reused` / `totals.written`** 四项增量——token 日统计的骨干,进程内严格单调,完成时更新,口径=「进引擎且结算」(含取消/断开的部分量)。
2. **`totals.prompt_ms` / `totals.decode_ms`** 增量——加权平均吞吐(Σwritten/Σdecode_ms,冻结 §3.3)。
3. **派生指标**:实际 prefill=prompt−reused;命中率=reused/prompt;取消+错误+断开数=Prometheus `requests_finished_total` 非 stop 分桶增量。
4. **C12 盲区兜底**:`basalt_queue_refused_total{full|timeout}` + `basalt_kv_refused_total{admit|grow}` 增量——引擎前失败在两个通道都拿不到明细,但至少能量化其规模。
5. 前提(全部继承 Phase 3):**严禁调 `/api/totals-reset`**;delta<0 记 gap 不回减;以 `<since>-<commit>-<started>` 实例 ID + `gaps.engine_start` 做重启检测;多模型必须逐模型轮询求和;Prometheus 分桶序列按「缺失=0」处理且其生命周期=server 进程(不持久)。

### 4.2 必须靠 Channel B(明细 /api/monitor)的
1. **按开始日归属的日统计**(冻结 §3.2):计数器增量落完成时刻,跨午夜长请求归属与明细不同——需要 `started_at` 的场合用 Channel B。
2. **reasoning token 拆分**(`usage.completion_tokens_details.reasoning_tokens`)、TTFT 分布、wallclock、draft 接受率的时序历史——totals/prom 只有聚合或直方图。
3. **错误/取消的逐条归因**(error 文本、http_status、path、model)——Channel A 只有计数。
4. **多模型 per-model 明细**(entries 带 model slug;Channel A 的 requests[] 无 model 字段)。
5. 但 Channel B 有**三重限制**(Phase 3 已量化):100 条/模型环(实测窗口仅覆盖 ~13 分钟)、三协议盲区(raw/kobold 不进)、服务重启清空。故 Channel B 只做**补充与对账**,不做主干。

### 4.3 断档后的基线恢复程序
1. **检测**:轮询发现 `totals.since` 或 `started` 变化(服务重启)、或 `gaps.engine_start` 变化(引擎重启)、或任一计数器 delta<0(人工 reset)。
2. **服务重启且无 totals 文件(当前部署)**:断档期(停机时长)内的请求**不可恢复**——引擎侧没有任何持久账本。处理:新 totals 设为新基线,停机区间记 `usage_gaps(kind=engine_restart 或 monitor_restart)`,当日 completeness 标注缺口。
3. **服务重启且有 totals 文件**:计数加性恢复(`totals.py:64-75`),since 回拨——实例 ID 变化但数值连续,基线直接沿用,无需 gap;但 requests[]/monitor 明细仍丢,Channel B 断档照记。
4. **引擎重启(totals 存活)**:totals 基线不动;gaps 区段重新基线化;best 已清;在途请求若死于引擎崩溃会以 finish=error 结算计入(不会悬空)。
5. **建议**(可选,供主代理决策):给引擎配 `--totals-file`(或含 config 启动),把「服务重启全归零」降级为「明细丢失、计数存活」——这是唯一能把 Channel A 断档面收窄到零的引擎侧手段;TokenMonitor 侧无需改代码,实例 ID 逻辑已兼容 since 回拨。

---

## 5. 总结:每日统计能否只靠累计计数器完整重建?

**部分能,不能完整重建。** 能完整重建的:累计请求数、输入 Token、输出 Token、缓存复用 Token、实际 Prefill(派生)、prompt/decode 耗时——这六类靠 `/metrics` totals 增量(多模型时逐模型轮询求和)即可按日核算,前提是服务进程不重启;一旦服务重启且无 totals 文件(当前部署的实况),断档期数据永久丢失,只能靠实例 ID 检测后重置基线并标注缺口,或者给引擎配 `--totals-file` 来消除这一断档面。不能完整重建的有三类:其一,取消/错误/断开的**分桶计数**——JSON totals 不分桶,必须叠加 Prometheus `basalt_requests_finished_total{finished_reason}`(仅非零导出、不持久、随服务重启归零);其二,引擎前失败(4xx、队列拒绝、排队中取消)——totals 与 monitor 双双不可见,只能靠 Prometheus 拒绝计数器量化规模;其三,**按开始日归属**的日切分、reasoning token 拆分、逐条错误归因——计数器只在完成时更新且无明细维度,这些必须依赖 Channel B 的 /api/monitor 明细(100 条环、三协议覆盖、重启即失)。因此 Phase 3.5 的结论是:Channel A 做 token 主干(高可靠、低成本、1s 轮询即可),Channel B 做归属修正与明细补充,Prometheus 端点做失败分桶与盲区量化,三者缺一不可,而「只靠累计计数器」在重启断档、失败分桶、日切归属三点上存在不可消除的结构性缺口。

---

## 附录 A:证据索引(源码)

| 结论 | 证据 |
| --- | --- |
| 唯一累加点,完成时更新 | `serve/service_finish.py:105-108`(requests_done+=1;prompt/reused/written/prompt_ms/decode_ms +=);`:57` busy 门 |
| 取消按部分 prompt 计 | `serve/service_finish.py:103` `prompt_tokens_seen` |
| 每请求写盘 | `serve/service_finish.py:109` `_save_totals()`;`serve/service_core.py:514-531` |
| 持久化键与路径规则 | `serve/totals.py:18`(TOTALS_KEYS 含 requests)、`:21-30`(totals_path_of)、`:33-39`(per-model)、`:64-75`(加性恢复) |
| reset 端点行为 | `serve/handler.py:1211-1224`;`serve/totals.py:102-110` |
| requests[] 环=12 | `serve/service_core.py:49` `REQUESTS_SHOWN=12`;`serve/service_status.py` metrics 切片 |
| history deque=500 | `serve/service_core.py:444` |
| monitor 环=100/模型,常开 | `serve/monitor.py:3`、`:17` `RECORDS = 100`;state 词表 `:143/:332/:211/:355` |
| r_NNNN 生成 | `serve/service_finish.py:129` `f"r_{account.requests_done:04d}"` |
| activity.requests=requests_done+busy | `serve/service_status.py:383` |
| best 随引擎 gen 清空 | `serve/service_status.py:316-321` |
| 引擎原地重启,service 存活 | `serve/service_load.py:143`;`serve/engine/process.py:472`(`gen += 1`)、`:655-658` |
| swap/park/evict 不碰计数 | `serve/service_load.py:493-500`、`:502-508`、`:525-530` |
| gaps 口径与生命周期 | `serve/engine/console.py:12-17`(XGAP 文档)、`:293-310`(gaps()) |
| raw/kobold 进 totals 不进 monitor | `serve/service_raw.py:226-238`;`serve/handler_raw.py:221-226`;`serve/handler.py:1283-1284`(monitor.begin 仅三协议) |
| embeddings 未实现 | `serve/handler.py:58-63` |
| ?model= 参数 | `serve/handler.py:706-735`(`:710`) |
| 多模型 totals 不合计 | `serve/router_status.py:33-99`、`:109-113` |
| Prometheus 映射与分桶 | `serve/prometheus.py:69`(finish 分桶)、`:287-295`(prompt/written/reused/finished_total)、`:262-265`、`:539-543`、`:94-96`(peak) |
| finish 词表 | `serve/service.py:312/:345/:368/:529/:555/:574-580/:601`;`serve/service_raw.py:147-224` |
| preemptions 引擎侧口径 | `docs/metrics.md:29-30`;peak 语义 `docs/metrics.md:50-51`;length≠KV 拒绝 `docs/metrics.md:32-33` |

## 附录 B:证据索引(活引擎实测,2026-12-28 21:10 +08:00)

| 端点 | 实测要点 |
| --- | --- |
| GET /metrics | 23 顶层键;totals.since=1798449542==started;requests 623→627;prompt 55.88M→56.20M;reused 53.56M→53.87M;written 695,834→702,577;gaps.decode_tokens=696,689(+0.12% vs written);requests[] 12 条(r_0616–r_0627,全 stop,无 model 字段);best(prefill r_0001 4567.8 tok/s / decode r_0244 174.8 tok/s);engine.version=0.10.0、lapilli=0.17.0、commit=1c40dc310a;conversation.parked=41 |
| GET /metrics?format=prometheus | 22,376 B;prompt_tokens_total=56,204,277、generation_tokens_total=702,577(≡written)、prefix_cache_hit=53,866,845(≡reused)、prefix_cache_query=56,204,277(≡prompt)、requests_finished_total{stop}=627(唯一非零分桶,与 r_0627 互证)、draft 619,641/376,714、preemptions=0、kv_refused=0/0;全部带 model_name 标签 |
| GET /api/monitor | 200;顶层 requests/in_flight/capacity;100 条;state∈{completed,generating};字段含 uuid4 id、model slug、started_at/finished_at、usage(cached_tokens/reasoning_tokens)、timings 15 键、wallclock_s、first_token_s;最老条目仅 ~13.4 分钟前;1 条在途 |
| GET /v1/status | activity.requests=624=totals.requests(623)+busy(1)【C8 复证】;uptime_s=13862;dialects=[chat/messages/responses];concurrency.running=2;last_timings.predicted_n=483;machine.gpu=Tesla V100-PCIE-32GB |
| GET /dashboard | 200 text/html 7,929 B,无计数 |
| GET /status | 最近一条请求实时视图(busy/phase/generated/tail/run_windows),无累计值 |
| GET /props | total_slots=3、build_info="basalt 0.10.0",无计数 |
| GET /health、/v1/models | ok;单模型 Qwen4-35B-A3B UD-Q8_K_XL-DQ8 |