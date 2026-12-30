# PHASE3.5 明细通道(Channel B)调研报告 —— /api/monitor

> **调研日期**:2026-12-28(Asia/Shanghai)
> **调研对象**:Lapilli 引擎源码 `C:\Users\mixiaobu\Desktop\ai\lapilli`(无 .git,无法直接核对提交号;活引擎实例锚点内含 `1c40dc310a`,见 §4.4 DB 实证,与任务书一致)+ 活引擎 `http://127.0.0.1:9091` + TokenMonitor 源码 + 线上 `monitor.db`。
> **方法**:源码通读(serve/monitor.py、handler.py、service_*.py、router*.py)+ 活引擎只读 GET 实测(21:00 前后多轮采样)+ monitor.db 只读查询(mode=ro)。
> **红线遵守**:全程未写 TokenMonitor 代码、未 POST/重启/改配置、未动 docs/ 其它文件。唯一产物即本文档。
> **运行等价性**:`bin\basalt.exe`(363,603,456 B)与 `serve\*.py` 的 LastWriteTime 均为 2026-12-24 16:28;引擎进程 PID 13456 启动于 2026-12-28 17:18:59(晚于源码)→ **活引擎运行的就是这份源码树**,实测行为可与源码互证。

---

## 0. 结论速览(TL;DR)

1. **`/api/monitor` 列表模式每模型保留 100 条**(`RECORDS=100`,monitor.py:17),远好于 `/metrics` requests[] 的 **12 条**(`REQUESTS_SHOWN=12`,service_core.py:49——任务假设的"256 条 ring buffer"与现状不符,实测=12)。按本机负载(实测 ~80 请求/小时,audit-phase3-basalt.md:243 记载上一会话 943 请求仅入库 136 条),100 条 ≈ **75 分钟**历史,12 条仅 ≈ 9 分钟。
2. **没有分页、没有按 id 增量、没有 fields= 裁剪**:唯一查询参数是 `id`;未知参数被静默忽略(实测:加 `fields=summary&limit=3&offset=5&since_id=abc&model=none` 仍返回全部 100 条、字节数不变)。
3. **列表含进行中请求**(实测 in-flight 时列表中同时出现 `queued`/`generating`/`completed`),按 `started_at` 倒序,每条自带 `model` 字段(多模型安全;`/metrics` requests[] 反而没有 model 字段)。
4. **两套 id 空间**:列表/单条的 id 是 **`uuid4().hex[:12]`**(monitor.py:142,12 位 hex),**不是 r_NNNN**;r_NNNN 是 `/metrics` 侧 `requests[]` 的 id(service_finish.py:129,来自 `account.requests_done` 计数器)。**冻结文档 §12「列表模式行与环形缓冲行按 id 去重合并」在字面上不可行——两者 id 根本不同**,这是本报告要修正的核心裁定。
5. **id 稳定性**:hex id 进程内稳定(实测两次拉取完全一致)、跨引擎热重载保留(Service 对象不重建)、server 重启后全新随机(48 bit,无复用问题)。r_NNNN 进程内单调、**无 9999 回绕**(`f"{n:04d}"` 只补零,第 10000 个请求是 `r_10000`)、server 重启归零(当前部署无 `--totals-file`,实测 `totals.since`=进程启动时刻)、按模型各自计数(多模型会重号)、三种协议共享同一空间。
6. **单条模式 `?id=X`** 额外提供 6 个正文字段:`input`/`output`/`reasoning`/`response`/`tools`/`tool_calls`(其余字段与列表摘要完全相同)。**这是正文的唯一来源**——列表模式没有。实测单条 ~205–218 KB(input 普遍打满 131072 字符截断),延迟 123–395 ms(忙时)。**竞态实测**:记录可能在列表拉取后、单条拉取前被挤出 100 条 deque → `?id=` 返回 404,必须容忍。
7. **UPSERT 覆盖风险**:在「只提交终态(completed/error)」前提下,completed→generating 回退、非空→null、token 回退**三种覆盖都不会发生**(状态机单向、字段只增不减、usage 终态一次写全)。真正的风险是**双通道重复行**(同一请求既有 r_ 行又有 hex 行 → daily_usage 重复计数),以及若干引擎侧数据质量边界(取消请求的 usage 缺失、timings 回退可能拷贝上一请求的)。
8. **建议的行源策略**:/api/monitor 可用时作为**唯一明细行源**(原子切换,requests[] 降级为回退),Channel A 的 `/metrics` 累计计数器继续负责缺口检测与对账;正文存**独立 request_content 侧表**(不塞进 request_log,保护聚合查询与保留策略)。
9. **自适应频率**:复用现有 1 s `/metrics` 轮询的 `totals.requests` 增量作为唤醒信号——有增量才拉列表(活跃期 3 s 一次),无增量 5 分钟后降为 30 s、30 分钟后 120 s;终态新 id 才落库,每个 id 的正文只拉一次。
10. **自动识别**:连接/重连/实例变更时 `GET /api/monitor` 探测,按响应形状(capacity、字段集、model 字段)记录能力;404(分端口部署)则回退 requests[]。**不要试图用"发参数看响应差异"探测参数能力——未知参数被静默忽略,探测不出来**(实测),未来引擎若加参数应在响应里显式声明版本号。

---

## 1. 调研范围与方法

| 数据源 | 位置 | 用法 |
|---|---|---|
| Lapilli 源码 | `C:\Users\mixiaobu\Desktop\ai\lapilli\serve\` | 通读 monitor.py(458 行)、handler.py 相关段、service_core.py、service_finish.py、router.py/router_status.py、service.py |
| 活引擎 | `http://127.0.0.1:9091` | 只读 GET:/api/monitor(多参数组合)、/api/monitor?id=×8、/metrics、/status;多轮延迟采样 |
| TokenMonitor | `internal\collector\basalt\`(collector.go/polling.go/metrics/requests.go)、`internal\storage\sqlite.go` | 只读 |
| 线上 DB | `%APPDATA%\TokenMonitor\monitor.db` | sqlite3 `mode=ro` 查询 request_log/engine_instances/collector_checkpoints/usage_hourly |
| 已有文档 | audit-phase3-basalt.md、basalt-adapter.md、PHASE3-ACCOUNTING-FREEZE.md、api-contract.md | 引用既有裁定与实测 |

启动参数(实测自 `start-qwen4-35b-a3b-fp4.bat`):**无 `--api-key`、无 `--totals-file`、无 `--web-port`、无 `--config`**;`--max-context 1048576 --max-running 3 --drafter dflash2 --spec 8` 等。

---

## 2. /api/monitor 列表模式:能力清单

### 2.1 路由、鉴权、端口拓扑

- 路由:`serve\handler.py:697` —— `if path == "/api/monitor":`,取 `rid = query.get("id")`;有 id 且未找到 → 404 `{"error":{"message":"request not found"}}`;否则 200。
- **`/api/monitor` 属于 WEB_PATHS**(handler.py:119-125,:121 明确列出)。若引擎以 `--web-port` 分端口运行,**API 监听器不提供该端点(404)**,只有 web 监听器提供。当前单端口部署无影响,但 TokenMonitor 的自动识别必须把 404 当作"通道不可用"处理(§6.5)。
- 鉴权:`_authorized()`(handler.py:628)仅在 `shared.api_key` 非空时要求 Bearer/x-api-key;当前部署无 key。TokenMonitor 的 client 已支持带 key(client.go),401 时可自然复用。
- 写路径:`POST /api/monitor/clear`(handler.py:897,monitor.py:161/442)丢弃**已完成**记录、保留进行中。**TokenMonitor 不应调用它**(只读纪律;即使用户在引擎 Web UI 点了 clear,TokenMonitor 已落库的行不受影响,内存 seen 集合也不会重复提交)。

### 2.2 记录生命周期与数据结构

`Monitor` 每个 Service 一个(service_core.py:459 `self.monitor = Monitor(self)`;副本池共享 primary 的 monitor,service.py:44-45)。

- **begin()**(monitor.py:135,由 handler.py:1283-1284 在请求路由完成、进入处理前调用,三种协议 `/v1/chat/completions`、`/v1/messages`、`/v1/responses` 共用):
  - `record = {"id": uuid.uuid4().hex[:12], "path": path, "model": req.get("model") or self.svc.model, "started_at": time.time(), "state": "queued", "finished_at": None, ...}`(monitor.py:142 起);
  - `input = json.dumps(req, indent=2)` 并按 `CHARS=131072` 字符截断(monitor.py:18),置 `input_truncated`;
  - `tools` = 请求提供的工具 schema(monitor.py:19 `TOOLS=128` 个上限、`TOOL_PARAMS=64`、`TOOL_TEXT=240`、`TOOL_CALLS=64`,monitor.py:19-22)。
- **流式捕获** `_eat`(monitor.py:266-332):逐 chunk 累积 openai/anthropic/responses 三协议的 delta;首个 content/reasoning/tool-call 到达时 `state="generating"` 并记 `first_token_s`;`usage` 在收到时**整体替换** `record["usage"] = dict(usage)`(monitor.py:327,OpenAI 流式通常只在最终 chunk 出现一次)。
- **finish()**(monitor.py:196-216):`finished_at=time.time()`、`wallclock_s`;SSE 无 http_status 时补 200(:208-209);`state != "error"` 则置 `"completed"`(:210-211);**timings 为空时回退拷贝 `svc.last_timings`**(:212-215,见 §5.2 场景③的数据质量注记)。
- **非流式钩子** `json(code, obj)`(monitor.py:334-363,handler.py:592 调用):写入 `response`(原始 body,截断)、`http_status`、`error`,并回填 `usage`/`timings`。
- **deque 上限**:`records` 为 `collections.deque(maxlen=RECORDS)`(RECORDS=100,monitor.py:17)——**新请求 begin 时追加,超过 100 条挤掉最旧的(通常是已完成的)**。进行中记录若期间有 100 个新请求开始,也会被挤出列表(finish 仍更新对象,但列表不再可见;边界场景,见 §5.2 场景⑦)。

### 2.3 默认条数与上限

- **每模型 100 条**(`RECORDS=100`,monitor.py:17,注释"requests kept in memory, per model")。
- 列表模式返回**全部已配置模型**的记录合并(`gather` 遍历 `router.services`,monitor.py:447-458),响应带 `capacity = RECORDS × 模型数`。
- **实测**:`capacity=100`(单模型部署),`requests` 数组长度=100(满),`in_flight=2`。
- 对比:`/metrics` requests[] 只暴露最近 **12** 条(`REQUESTS_SHOWN=12`,service_core.py:49;router_status.py:85/112、service_status.py:287 截断)。内部 history deque 虽为 500(service_core.py:444),但 /metrics 只取 12。**TokenMonitor 现有代码已按 12 条窗口编写**(metrics/requests.go:7-14 注释明确"MOST RECENT 12")。

### 2.4 分页 / 增量 / fields= 参数:**全部没有**

源码:handler.py:697-705 只读取 `id` 一个查询参数;monitor.py 的 `snapshot`/`gather` 无任何过滤、分页、游标逻辑。

**实测**(2026-12-28 21:00 前后):

| 请求 | 返回条数 | 字节 | 结论 |
|---|---|---|---|
| `GET /api/monitor` | 100 | 100,478 | 基线 |
| `GET /api/monitor?fields=summary&limit=3&offset=5&since_id=abc&model=none` | 100 | 100,492 | **未知参数被静默忽略**:不裁剪、不分页、不报错 |

推论:
- **无法按 id 增量拉取**(`?since_id=X` 无效)——增量只能由 TokenMonitor 客户端侧用 seen 集合实现;
- **无法用查询参数裁剪字段**(没有 `fields=`)——但**列表模式本身就是"去正文"的裁剪**(§2.7),这已经是引擎内建的带宽优化;
- 分页无意义:一次就给全量(≤100×模型数 条摘要)。

### 2.5 是否含进行中请求:**含**

- 源码:begin 时即入 deque(state="queued"),finish 只改状态不删除;`snapshot` 返回 `reversed(self.records)` 全量(monitor.py:430-440)。
- **实测**(引擎 in_flight=2 时):列表 100 条中 `states: generating=1, queued=1, completed=98`(另一轮为 generating=2, completed=98)。进行中记录 `finished_at=null`,部分字段(usage/output)尚缺。
- 状态词汇:`queued → generating → completed | error`,**单向,不回退**(没有任何代码路径把记录改回更早状态)。

### 2.6 时间戳字段

| 字段 | 含义 | 精度 | 出处 |
|---|---|---|---|
| `started_at` | **请求到达**时刻(handler 路由完成后立即 begin) | float epoch **秒**(µs 级,实测 `1798462661.022899`) | monitor.py:142-146 |
| `finished_at` | 请求结束时刻(finish()) | 同上 | monitor.py:204 |
| `wallclock_s` | 端到端墙钟(含排队) | round 3 位 | monitor.py:205 |
| `first_token_s` | 首 token 延迟(相对到达) | float | monitor.py:330-332 |

注意与 `/metrics` 的 `time` 字段语义差异:`/metrics` requests[] 的 `time` = `st["started"]` = **引擎开始读 prompt 的时刻**(service_finish.py:19 `_start_request` 里 `started=time.time()`,"请求离开队列、引擎开始读 prompt"),**晚于** monitor 的 `started_at`(到达时刻),差值=排队时间。**两个时间戳不能直接相等匹配**,只能按"完成时刻"近似关联(§5.3)。

### 2.7 content 字段与列表裁剪

记录全字段(monitor.py:142-155 + finish/_eat/json 写入):

`id, path, model, started_at, finished_at, state, stream, response_format, input, input_truncated, output, output_truncated, reasoning, reasoning_truncated, response, response_truncated, tools, tool_calls, tool_calls_truncated, error, http_status, usage, timings, wallclock_s, first_token_s`

- **列表模式摘要** `_summary`(monitor.py:384-390)排除 `_SUMMARY_SKIP = ("input","output","reasoning","response","tools","tool_calls")`(monitor.py:29)及 `_` 前缀内部键,**保留** `usage`、`timings`、`error`、全部 `*_truncated` 标志、时间戳、state、http_status。
- **单条模式** `_detail`(monitor.py:393-427)返回全字段,并从流缓冲(`_bufs`)物化 `output`/`reasoning`/`tool_calls.arguments` 文本。
- **实测键差**(同一记录,列表 vs `?id=`):单条仅多出 `input, output, reasoning, response, tools, tool_calls` 六键,其余完全一致。
- **正文字段内容**:
  - `input`:**完整请求 JSON dump**(`json.dumps(req, indent=2)`),含 system prompt、全部历史消息、工具 schema、多模态 part;base64 图片也会进来。截断 131072 字符。
  - `output`:assistant 正文文本(流式从缓冲物化)。
  - `reasoning`:思考文本。
  - `response`:**非流式**原始响应 JSON body(流式请求为空——实测流式记录 `response=""`)。
  - `tools`:提供的工具 schema(≤128 个,description 截 240 字符)。
  - `tool_calls`:`[{id, name, arguments}]`(≤64 个,arguments 截 131072 字符)。
- **对 request_log 的意义**:列表摘要已含落库所需的一切 token/时间/状态字段(usage.prompt_tokens、usage.completion_tokens、usage.prompt_tokens_details.cached_tokens、timings.*、started_at/finished_at、state、error、http_status)。**正文是纯增量信息,拿不到正文不阻塞落库**——这是 Channel B 设计的关键杠杆(§6.4)。

### 2.8 响应体大小与延迟(实测)

采样窗口:2026-12-28 20:57–21:10,引擎**忙时**(in_flight=2,两个真实推理请求在跑,GIL 与生成线程竞争)。

| 端点/参数 | 条数/内容 | 字节 | 延迟(ms) | 样本 |
|---|---|---|---|---|
| `GET /api/monitor` | 100 条摘要 | 100,373–100,492 | 178.9 / 179.3 / 184.6 / 185.9 / 199.9 / 201.6(第二轮均值 **188.4**);第一轮 10 次:469.8(冷)/195.6/221.1/225.9/238.1/238.2/238.1/227.6/231.5/240.5(均值 252.6) | 16 |
| `GET /api/monitor?id=<hex>` | 1 条全量 | 205,207–217,525 | 123.1 / 326.8 / 341.5 / 353.1 / 372.5 / 394.9 / 395.0 | 7 |
| `GET /metrics` | 12 条 requests[] + 全部状态节 | 18,419 | 314.6 | 1 |
| `GET /status`(基线对照) | 小 JSON | <1 KB | 31.5–36.1(均值 33.3) | 6 |

- **/api/monitor 的专属开销 ≈ 150–220 ms**(相对 /status 基线),主因是 Python 对 ~100 KB 的 `json.dumps`(GIL 与 2 个生成线程竞争)。空闲期应更低(无 GIL 竞争),但**未实测**(红线:不制造推理请求;引擎整晚有流量)。
- 单条详情稳定在 **~205–218 KB**:`input` 字段普遍打满 131072 字符截断(本机请求 prompt 50–97K token,对话历史长),是体积主导项。
- 404 样例:`?id=deadbeef0000` → 404 `{"error":{"message":"request not found"}}`。

### 2.9 引擎负载机制(源码)

- `gather`(monitor.py:447-458)→ 每 Service `snapshot()`(monitor.py:430-440):**持 Monitor 自己的 `self.lock`**(不是 svc.status_lock,与 /metrics 读不互斥)遍历 ≤100 条记录,各做一次 `_summary` dict 拷贝(含 usage/timings/error 的浅拷贝,:384-390);合并后按 `started_at` 倒序排序。
- `json.dumps` 在锁外的 `_json` 里执行——**大头是序列化 CPU(~100 KB → 忙时 ~150 ms),不是锁**。
- 锁持有期(遍历+拷贝)估计毫秒级;单条 `?id=` 是 `reversed(records)` 线性找 + `_detail` 物化缓冲文本,同样 O(≤100)。
- **负载结论**:列表模式按 3–5 s 节奏轮询,引擎额外 CPU ≈ 3–6%(忙时,单核),锁竞争可忽略;按 1 s 节奏则 ≈15–20%,不值得(列表内容变化频率远低于 1 s——完成事件才是)。这直接决定 §6.4 的频率设计。

---

## 3. 单条模式 `?id=X`:验证它额外提供什么

### 3.1 额外提供的字段(实测键差 + 内容样例)

相对列表摘要,**仅多 6 个正文字段**(§2.7)。实测 5 个已完成记录(21:10):

| id | 字节 | 延迟 ms | input | output | reasoning | tool_calls(JSON) | usage(prompt/completion/cached) |
|---|---|---|---|---|---|---|---|
| cb1e36ae6726 | 205,869 | 394.9 | 136,044 字符 | 0 | 249 | 371 | 61,008 / 169 / 60,777 |
| fcf106ef7402 | 205,207 | 326.8 | 136,004 | 0 | 646 | 392 | 37,063 / 282 / 36,694 |
| f19ba5d4faa3 | 217,525 | 395.0 | 134,140 | 367 | 13,198 | 1,072 | 96,978 / 3,521 / 95,755 |
| 72d7ddf01fe2 | 207,238 | 353.1 | 134,543 | 0 | 1,002 | 331 | 51,335 / 354 / 49,650 |
| 8c2a49f96aa3 | (404,见 §3.2) | — | — | — | — | — | — |

- `output=0` 的记录是流式 tool-call 请求(正文进了 tool_calls/reasoning);`tools` 字段实测 79 个 schema;`response` 为空(流式)。
- `usage` 结构:`{prompt_tokens, completion_tokens, total_tokens, prompt_tokens_details:{cached_tokens}, completion_tokens_details:{reasoning_tokens}}`;`timings` 结构:`{cache_n, prompt_n, prompt_ms, prompt_per_second, predicted_n, predicted_ms, predicted_per_second, decode_windows, draft_n, draft_n_accepted, ...}`(实测 72d7ddf01fe2:`cache_n=49650, prompt_n=1685` → `cache_n+prompt_n=51335=prompt_tokens` ✓,可用于 §5.2 场景⑨的 token 回退推算)。

### 3.2 404 语义与"列表→单条"竞态(实测)

采样第 5 个 id(列表第 100 位、最旧记录)时,`?id=8c2a49f96aa3` 返回 **404 "request not found"**——该记录在列表拉取后、单条拉取前的间隙里**被新完成的请求挤出 100 条 deque**(引擎当时持续有请求完成)。

结论:
- `?id=X` 的 404 是**正常竞态**,不是错误:TokenMonitor 必须把 404 当作"正文不可得"(行照落,正文缺席),不能重试轰炸;
- 反过来说,**正文拉取有窗口期**:从记录进入 deque 到被挤出,最多 100 个新请求的时间(本机 ~75 分钟)。只要 Channel B 的拉取节奏不像现在这样停几小时,窗口绰绰有余;
- 这也再次印证:**行(摘要)与正文(详情)必须解耦**——行从列表就能落,正文尽力而为。

### 3.3 何时用:对契约「?id=X 永久禁止」的修订建议

冻结文档 §12(PHASE3-ACCOUNTING-FREEZE.md:263)裁定"`?id=X` 单条模式(含对话内容)**永久禁止**,任何配置下都不调用"。该裁定的动机是防止"轮询单条 id"造成的重复拉取与带宽浪费(契约红线历史)。

**调研结论:若 Phase 3.5 的目标是"补全正文",单条模式是正文的唯一来源,永久禁止必须修订。** 建议改为**纪律性使用**:

1. **每个 id 至多拉一次**(seen 集合 + DB 存在性检查),绝不重复轮询同一 id——保留原红线精神;
2. **只对终态(completed/error)记录拉**,进行中记录不拉(字段不全,拉了也白拉,且还会再变);
3. **单飞串行**(一次一个 `?id=`,复用 polling.go 的 single-flight 模式),每周期限量(建议 ≤8 个),避免突发完成时延迟尖峰;
4. **404 容忍**(§3.2),不重试;
5. 正文拉取**不阻塞行落库**(行来自列表摘要,已完整)。

---

## 4. id 稳定性

### 4.1 核心发现:两套 id 空间

| | `/api/monitor`(Channel B) | `/metrics` requests[](Channel A 现状) |
|---|---|---|
| 格式 | `uuid.uuid4().hex[:12]`(monitor.py:142) | `f"r_{account.requests_done:04d}"`(service_finish.py:129) |
| 样例(实测) | `c932294c60a4` | `r_0558` |
| 生成时机 | 请求**到达**时(begin) | 请求**完成**时(history.append) |
| 排序性 | 无(随机) | 单调递增(每模型) |
| model 字段 | **有** | **无**(多模型下 /metrics requests[] 无法区分模型;router_status.py:85 的 loaded_requests 才补 model) |

**TokenMonitor 现状用 r_NNNN 做主键后缀**(requests.go:118 `ID: instanceID + ":" + e.ID`);Channel B 引入 hex id 后,**同一请求在两个通道里是两个不同的 id**——这直接否定了"按 id 去重合并"的可行性(§5.3)。

### 4.2 r_NNNN(/metrics 侧)

- **进程内单调**:`requests_done` 每完成一个请求 +1(service_finish.py:105),id 随之递增。实测当前会话(17:18 启动)从 r_0001 到 r_0637+(checkpoint seq=637,monitor.db 实测)。
- **无 9999 回绕/进位问题**:`:04d` 只是**最少补零到 4 位**,不是模 10000。第 10000 个请求的 id 是 `r_10000`(5 位),之后 `r_10001`……**永不复用、永不回绕**。TokenMonitor 的 `parseReqSeq`(requests.go:190-203)按任意位数解析,int64 无压力;但注意**字符串序在超过 4 位后不再等于数值序**(`"r_1000" < "r_0999"`),任何按 id 字符串排序/取 MAX 的逻辑都要改用 parseReqSeq 后的整数。
- **server 重启归零**:`requests_done = 0`(service_core.py:445,注释"finished requests since start")。仅当配置了 `--totals-file` 时 `load_totals` 才从档恢复(service_core.py:484-505,:499-500 `if "requests" in merged: self.requests_done = merged["requests"]`)。**当前部署无 --totals-file**(实测 bat 全文 + `totals.since`=1798449542=进程启动时刻)→ 每次 server 重启从 r_0001 重来。
- **引擎进程崩溃重启(不重启 server)**:Service 对象存活,`requests_done` 延续,r_NNNN 继续(不重置)。
- **多模型各自计数**:accounting 挂在每个 Service 上(`self.accounting = self`,service_core.py:461)→ **不同模型会有同号 r_NNNN**(两个模型都有 r_0001)。单模型部署无影响;多模型 + requests[] 行源存在**归属歧义**(requests[] 无 model 字段),这是 Channel B(记录自带 model)的一个额外优势。
- **跨协议共享**:chat/anthropic/responses 三协议都走同一 Service 的同一计数器 → 共享同一 id 空间;`path` 字段区分协议。

### 4.3 hex id(/api/monitor 侧)

- **进程内稳定**:实测间隔 0.5 s 两次拉取,id 列表与顺序完全一致。
- **无复用、无进位问题**:uuid4 随机 48 bit,deque 里同时最多 100×模型数 条,日千级吞吐下碰撞概率可忽略(生日界:~2^24 条才有 50% 碰撞);且 TokenMonitor 主键还带实例锚前缀。
- **server 重启后全新随机**:deque 清空,新记录新 id;旧 id 不会以旧含义复现。**不存在 r_NNNN 那种"重启后 r_0001 复用"问题**——实例锚 + 随机 id 双重保险。
- **模型热重载(unload→load)后不重排、不清空**:实测源码 router.unload(router.py:611+)只停引擎、Service 留在 `router.services`;`gather` 遍历 services 取 monitor → **Monitor 的 deque 跨热重载保留,hex id 不变**。(源码结论,未实测——红线不允许 POST /unload。)
- **多模型不冲突**:每条记录自带 `model`;不同模型的记录混在同一列表(gather 合并),id 各自随机,无冲突。
- **引擎进程崩溃重启**:Service 存活 → Monitor 保留 → hex id 与历史延续。
- **唯一的清空路径**:`POST /api/monitor/clear`(用户手动)与 server 进程重启。

### 4.4 生命周期矩阵

| 事件 | /api/monitor hex id | /metrics r_NNNN | TokenMonitor 实例锚(`<since>-<commit>-<started>`) |
|---|---|---|---|
| 请求完成 | 生成,永久(直到被挤出/deque 满) | 生成,单调 | 不变 |
| 模型 unload→load(热重载) | **保留,不变** | 延续 | 不变 |
| 引擎进程崩溃→自动重启 | **保留,延续** | 延续 | 不变(gaps.engine_start 变化) |
| server 进程重启 | **清空,新随机** | **归零, r_0001 重来**(无档时) | **移动**(started 变;since 有档时保留最早值)→ 新行 id 前缀,无碰撞(requests.go:108-115 已处理) |
| 模型 remove(从服务移除) | 该模型记录消失(gather 不再含) | 同 | — |

**DB 实证**(monitor.db,mode=ro,21:11):`engine_instances` 恰有两行——旧实例 `1798427870-1c40dc310a-1798427870`(11:14 会话)与新实例 `1798449542-1c40dc310a-1798449542`(17:19 会话,restart_count=0);request_log 1047 行横跨两实例,最旧行 `1798427870-...:r_0778`,最新 `1798449542-...:r_0637`。**两个实例锚共存、互不碰撞,正是 §4.2 设计的运行时证据。**

---

## 5. TokenMonitor 现状与 UPSERT 覆盖风险

### 5.1 现状摘要(只读核对)

- **行 id**:`instanceID + ":" + e.ID`(requests.go:118),instanceID=`<since>-<commit>-<started>`(metrics/engine.go composeInstanceID;polling.go:239-243 注明展示前缀与行 id 前缀是两种宽度)。
- **写入**:`INSERT OR REPLACE INTO request_log`(sqlite.go:194-198 InsertRequests、:242-246 insertRequestLogTx)——**主键冲突 = 删旧行插新行,全列覆盖**(语句列出全部列,无部分列保留语义)。
- **去重**:内存 `seen` 集合(requestTracker,requests.go:47-57/88-101),按 id 防重发;`resetIDSpace`(server 重启)时清空重放(requests.go:68-75);**落库后不再重发同一 id**(终态行不可变,REPLACE 实际退化为 insert-once)。
- **提交链路**:OnMetrics 产行 → queueRowsLocked 暂存(polling.go:506-517)→ flushLocked 一个事务 CommitRequests(行 + 受影响日期的 daily_usage 重算,polling.go:538-563、sqlite.go:388-406)。
- **检查点**:collector_checkpoints 持久化 `last_request_id_seq`(monitor.db 实测:新实例 seq=637、totals_requests_at_checkpoint=637、totals_prompt_at_checkpoint=57,093,158)。
- **schema**:request_log 15 列(sqlite.go:76-92),**无任何正文字段**;聚合查询 rowsBetween 显式列 SELECT(sqlite.go:483-486,**不是 SELECT ***——加正文列不会拖慢聚合,但见 §6.2 的保留策略论点)。
- **轮询**:/metrics 与 /slots 各 1 s(engineMS/slotsInterval,polling.go:110-142/267-297),单飞、interval-gate、断线退避(reconnect.go)。

### 5.2 UPSERT 覆盖风险逐场景分析

前提说明:以下①–⑤针对"Channel B 若把 /api/monitor 记录写入 request_log"的假想;**结论先行:只要坚持"只提交终态行",INSERT OR REPLACE 保持不变即安全。**

| # | 场景 | 会发生吗 | 机理与证据 | REPLACE 后果 |
|---|---|---|---|---|
| ① | completed→generating 状态回退 | **不会** | 状态机单向(queued→generating→completed/error,§2.5);没有任何代码把记录改回早先状态;finish 只写一次(finished_at is None 守卫,monitor.py:204) | 无覆盖发生 |
| ② | 非空→null 覆盖(usage/timings 被空值冲掉) | **不会**(终态前提下) | 记录字段只增不减:usage 终态一次写全(_eat 整体替换 :327 / json() 钩子),timings finish 时兜底(:212-215);终态行再被拉到时字段是超集 | 重拉=同值重写,幂等 |
| ③ | token 回退(后到的行 token 变小) | **不会**(终态前提下) | 同一记录 usage 单调(中途流式 usage 只增;终态一次成型)。注:timings 兜底拷贝 `svc.last_timings`(monitor.py:212-215)理论上可能拿到**上一请求**的 timings(顺序不保证)——这不是回退,是**错值**风险,实测样本 prompt_ms/cache_n 均与本请求 prompt_tokens 自洽(51,335=49,650+1,685),按"尽力而为"对待即可 | 无回退可覆盖 |
| ④ | server 重启后 r_0001 复用碰撞 | **已被现状处理** | 实例锚含 `started`,重启后锚移动(requests.go:108-115);DB 实测双锚共存(§4.4) | 无碰撞 |
| ⑤ | hex id 碰撞 | **可忽略** | uuid4 48 bit + 实例锚前缀(§4.3) | — |
| ⑥ | **双通道重复行** | **会(若不做单源切换)** | 同一请求:Channel A 落 `…:r_0558`,Channel B 落 `…:c932294c60a4` → request_log 两行、daily_usage 重复计数。**这是 Channel B 的真正风险** | 见 §5.3/§6.1 |
| ⑦ | 进行中记录被挤出 deque | 边界场景 | 一个请求运行期间若有 100 个新请求 begin,它被挤出(monitor.py:17 deque + begin 追加);finish 仍更新对象但列表不可见 → **终态永远观察不到 → 行不落** | 行缺失(计入 gap),不是覆盖 |
| ⑧ | 用户点引擎 UI 的 clear | 无害 | clear 只删引擎侧已完成记录(monitor.py:161);TokenMonitor 已落库的行、seen 集合均不受影响,不会重发 | 无 |
| ⑨ | 采集器(TokenMonitor)重启 | 无害 | seen 集合丢失 → 重拉列表 → 终态行原值 REPLACE(幂等);正文表若存在,同 id 重写同值 | 无 |
| ⑩ | 取消/断连请求的语义损失 | **会(数据质量,非覆盖)** | monitor 不感知 finish=cancel/disconnect:客户端断开 → finish() 照常把 state 置 completed、http_status 补 200(monitor.py:208-211)→ **Channel B 无法区分"干净完成"与"中途取消"**(Channel A 的 mapFinish 可以,requests.go:172-186)。且 OpenAI 流式取消时 usage 可能整体缺失 → token 落 0;可用 `timings.cache_n + prompt_n` 回退推算 prompt(§3.1 实测等式) | 状态词退化为 completed/error 二值;建议引擎侧补 finish 字段(§6.6)或接受损失 |

**结论:INSERT OR REPLACE 本身不是问题,"写什么"才是。** 终态-only + 幂等重拉的前提下,REPLACE 永远只会"同值重写"或"部分→完整"的单向升级(后者仅在"先落进行中行"的设计下出现,而本方案不落进行中行)。若仍想要 belt-and-braces,可用带守卫的 UPSERT(§6.3)。

### 5.3 冻结文档 §12 裁定的缺陷(需修订)

PHASE3-ACCOUNTING-FREEZE.md:263 裁定:"开启后**列表模式行与环形缓冲行按 id 去重合并**入 request_log(status/时间/token 以监控观测为准,列表模式补 id 与元数据)"。

**缺陷:两个来源的 id 空间不同**(r_NNNN vs hex,§4.1),"按 id 去重"字面上不可能——同一请求在两个来源里 id 必然不同,要么双行(重复计数),要么必须做**完成时刻启发式匹配**(`/metrics` 的 `time + duration_s`(duration 已 round 到 0.1 s,service_finish.py:131)≈ monitor 的 `finished_at`,容差 ±0.1–0.2 s,再叠加 prompt_tokens/model 校验)——可行但脆弱(并发完成、取消请求 usage 缺失、跨零点)。

**修订建议:放弃"双源去重",改为"单源切换"**(§6.1):Channel B 可用时,行源整体切到 /api/monitor,requests[] 只作回退。切换是原子的:切换瞬间停止 r_ 行产出;deque(100 条)⊇ 环形窗口(12 条),首次列表拉取会把窗口内未落库的完成请求全部补上——**不丢不重**。

---

## 6. Channel B 设计建议

### 6.1 行源策略:单源切换 + 回退(推荐)

**方案 A(推荐):/api/monitor 为唯一明细行源**

- 自动识别确认 /api/monitor 可用后,**原子切换**:requests[] 停止产行(其 seen 集合/lastSeq 照常维护,继续服务缺口检测),列表模式的终态记录成为唯一行源。
- 行 id 改用 `instanceID + ":" + hexid`。切换点之前的历史行(r_NNNN 后缀)原样保留——新旧行按时间自然分段,daily_usage 聚合不受影响(每请求只在一侧出现一次)。
- 缺口检测不变:`totals.requests` 增量 vs 落库行数(现有 reconcileLocked 链路),12 条窗口的丢失告警从此大幅减少(100 条窗口)。
- 回退:/api/monitor 404/不可达/结构漂移 → 自动降回 requests[] 行源(现有代码路径),Channel B 故障绝不影响 Channel A。
- **代价(如实披露)**:相对 requests[] 丢失 `slot`、`pcie_share`、`ssd_share`、`draft_len`、`hit_rate`(可推导:cached/prompt)字段;`duration_s`(引擎侧时长)变为 `wallclock_s`(端到端,含排队)——request_log.duration_ms 语义变化需在文档/DTO 注明;取消请求的状态区分损失(§5.2 场景⑩)。这些字段均为展示层增强项,非核算必需;若需要,建议引擎侧扩展(他们 own 这个 fork:给 monitor 记录补 `finish`/`slot` 各一行即可,见 §6.6)。

**方案 B(对比):双源 + 完成时刻关联**

- r_ 行为规范行;hex 行提供正文与元数据;用 `time+duration_s ≈ finished_at`(±0.15 s)+ prompt_tokens + model 做匹配。
- 优点:保留全部 requests[] 字段;缺点:启发式匹配的歧义/漂移/取消请求缺失处理复杂,代码量与测试面大得多。**仅当方案 A 的字段损失不可接受时才选 B**(或推动引擎扩展后回到 A)。

### 6.2 存储设计:正文进独立侧表(推荐),不塞 request_log

```sql
CREATE TABLE IF NOT EXISTS request_content (
  id                  TEXT PRIMARY KEY,   -- 与 request_log.id 同值(instance:hex)
  model               TEXT NOT NULL,
  path                TEXT,
  state               TEXT NOT NULL,      -- 抓取时终态:completed | error
  input               TEXT,               -- 完整请求 JSON dump(截断标志见下)
  output              TEXT,
  reasoning           TEXT,
  response            TEXT,
  tools               TEXT,               -- JSON 数组
  tool_calls          TEXT,               -- JSON 数组 [{id,name,arguments}]
  error               TEXT,               -- JSON
  input_truncated     INTEGER NOT NULL DEFAULT 0,
  output_truncated    INTEGER NOT NULL DEFAULT 0,
  reasoning_truncated INTEGER NOT NULL DEFAULT 0,
  response_truncated  INTEGER NOT NULL DEFAULT 0,
  tool_calls_truncated INTEGER NOT NULL DEFAULT 0,
  fetched_at          INTEGER NOT NULL    -- unix ms
);
CREATE INDEX IF NOT EXISTS idx_request_content_fetched ON request_content(fetched_at);
```

理由:
- **保护聚合**:rowsBetween 虽已显式列 SELECT(sqlite.go:483-486),但同表加 6 个大 TEXT 列会改变页布局与 VACUUM/备份行为;侧表让 request_log 保持"瘦",usage_hourly/daily_usage 重算路径零改动。
- **保留策略解耦**:正文体积大(实测 ~205–218 KB/条,`input` 主导;按本机 ~80 请求/小时 ≈ 16 MB/小时、满负荷 ~0.4 GB/天),应允许**比 request_log 更激进的保留**(如 3–7 天,Prune 复用 sqlite.go:784-794 的分批 DELETE 模式);request_log 行(瘦)可留更久。
- **可选降级开关**:若部署嫌大,可配置只存 `output+reasoning+tool_calls`(丢 input/response 两个大头)——token/时间核算完全不受影响,只损失"重放请求"能力。
- 写入时机:与行落库**解耦**——行先落(列表摘要即完整),正文异步补(§6.4);正文缺失不产生假数据(NULL 即"未获取",fetched_at 区分"未拉取")。

### 6.3 写入条件(UPSERT 策略)

**request_log(行)**:
- **只提交终态**:`state ∈ {completed, error}`(error → status=failed;http_status≥400 或 error 非空 → failed;其余 completed)。进行中(queued/generating)只供展示(沿用 /slots 通道),**不落库**——一刀切消灭 §5.2 场景①②③。
- 保持 `INSERT OR REPLACE`:终态行不可变,重拉=同值重写(幂等);实例锚保证跨重启不碰撞。
- 可选防御(若担心非常规路径写入半截行):`ON CONFLICT(id) DO UPDATE SET ... WHERE request_log.status NOT IN ('completed','interrupted','failed') OR excluded.status IN ('completed','interrupted','failed')` ——即"终态行可被终态行/更完整行覆盖,非终态不被空值冲掉"。**本方案下非必需**。

**request_content(正文)**:
- `INSERT ... ON CONFLICT(id) DO UPDATE SET output=COALESCE(excluded.output, request_content.output), ...(每个可空字段同理), fetched_at=excluded.fetched_at`——**非空优先**守卫:即使将来引入"进行中先落、终态覆盖"的设计,正文也只会被更完整的值覆盖,不会非空→null。
- 每 id 只拉一次(§3.3 纪律);404 → 不写(行仍在),不重试。

### 6.4 轮询策略(自适应频率 + 增量 + 字段裁剪)

契约要求"计数器有变化才拉明细、空闲时降频"。/api/monitor 无增量参数(§2.4),因此**增量与唤醒全部由客户端侧实现,唤醒信号复用现有 1 s /metrics 轮询(零额外请求)**:

| 阶段 | 触发条件 | 列表拉取节奏 | 正文拉取 | 依据 |
|---|---|---|---|---|
| 活跃 | `totals.requests` 增量>0,或 live 有 generating,或最近 60 s 内有完成 | **3 s** | 每个新终态 id 一次,单飞,每周期 ≤8 个 | 忙时列表 ~190 ms CPU/次 → 3 s 节奏 ≈ 6% 单核;1 s 节奏 ≈18% 不值 |
| 半空闲 | 连续 5 min 无增量 | **30 s** | 同上(通常无新 id) | 列表 98 KB/次,30 s ≈ 3 KB/s |
| 空闲 | 连续 30 min 无增量 | **120 s** | 同上 | 仅保活与兜底(防漏) |
| 唤醒 | 任何时刻 /metrics 显示增量>0 | 立即回到活跃节奏 | — | /metrics 已在轮询,信号免费 |

- **增量实现**:内存 seen hex-id 集合;列表返回后只处理未见过的终态 id。采集器重启后 seen 丢失 → 重拉列表 → 已落库 id 走幂等 REPLACE(§5.2 场景⑨),无重复行。可选优化:用 `started_at > 上次落库最大 started_at − 重叠窗` 预过滤,但 id 集合才是真相(列表按 started_at 倒序,gather monitor.py:456)。
- **字段裁剪**:列表模式天然就是"无正文裁剪"(§2.7)——**不要**为了省带宽去拉单条再挑字段;单条只为正文服务。
- **失败处理**:Channel B 独立健康状态(仿 connTracker),失败退避但**绝不影响 /metrics//slots 通道**;连续失败 N 次 → 降级回 requests[] 行源并记录原因。
- **带宽实测外推**:活跃突发 10 完成/分钟 → 列表 20 次/分 × 98 KB + 正文 10 次/分 × 207 KB ≈ **2.2 MB/min(~37 KB/s)**,localhost 可忽略。

### 6.5 自动能力识别(用户零配置)

**探测时机**:连接成功边沿、实例变更(instanceChanged)、重连、引擎版本变化、用户手动"重新检测"。

**探测流程**(全部只读 GET,总预算 ≤2 次请求):

1. `GET /api/monitor`(无参,5 s 超时)。
   - **200 + JSON** 且 `requests` 为数组、`capacity` 为数字、`in_flight` 为数字 → **可用**。记录能力:
     - `capacity ≥ 12` → 优于环形窗口,启用列表行源;`capacity < 12`(理论上不会,除非模型数为 0)→ 标记但仍可用;
     - 记录字段集:`{id, state, started_at, finished_at, usage, timings}` 全在 → 行源合规;含 `input/output/reasoning/response/tools/tool_calls`(单条探测确认,见 2)→ 正文能力开启;
     - 记录 `model` 字段存在 → 多模型安全。
   - **404** → 端点不存在(旧版本引擎,或分端口部署打到了 API 监听器,§2.1)→ **回退 requests[] 行源**,状态栏注明原因;
   - **401** → 带已配置 API key 重试一次(现有 client 行为);仍 401 → 回退并注明;
   - **非 JSON/5xx/超时** → 回退 + 退避重试(下个探测窗口再试)。
2. (仅当步骤 1 通过,且需要确认正文能力时)`GET /api/monitor?id=<列表第一条的 id>`:200 且含 `input` 键 → 正文能力确认;404 → 竞态(§3.2),稍后用新 id 再确认一次。**此探测每会话至多 1 次。**
3. **不要探测"参数能力"**:未知参数被静默忽略(§2.4 实测),`?fields=`/`?limit=` 发过去响应不变,无法区分"支持"与"忽略"。**建议引擎侧在响应里加一个显式版本号**(如 `"monitor_api": 1`),未来若加 `fields=`/`since=` 参数,TokenMonitor 按版本号协商,而不是猜。

**运行期再评估**:每次实例变更/重连重走探测;Channel B 运行中连续失败 → 降级回退(§6.4);恢复 → 重新探测升级。全程无需用户配置——冻结文档的 `engine.monitor_list_enabled`(默认 false,opt-in,PHASE3-ACCOUNTING-FREEZE.md:263)可保留为**手动覆盖开关**(auto/on/off 三态,默认 auto),但默认路径零配置。

### 6.6 字段映射(/api/monitor → request_log,方案 A)

| request_log 列 | Channel A 现状(/metrics) | Channel B 来源(/api/monitor) | 备注 |
|---|---|---|---|
| id | `instance:r_NNNN` | `instance:hexid` | 切换点分段 |
| started_at | `time×1000`(引擎开始读 prompt) | `started_at×1000`(**到达时刻**) | 语义更准(含排队),跨切换点比较时注意 |
| ended_at | time+duration_s | `finished_at×1000` | — |
| status | mapFinish(finish) 三值 | state=error/http≥400→failed,其余 completed | **cancel/disconnect 不可区分**(§5.2⑩);可选引擎扩展补 finish 字段 |
| input_tokens | prompt_tokens | `usage.prompt_tokens`;缺失时回退 `timings.cache_n + timings.prompt_n` | 取消请求 usage 可能缺失(§3.1 实测等式成立) |
| output_tokens | output_tokens | `usage.completion_tokens` | — |
| cached_tokens | reused | `usage.prompt_tokens_details.cached_tokens`(或 `timings.cache_n`) | — |
| prefill_tokens | input−cached(推导) | 同 | 推导规则不变 |
| duration_ms | duration_s×1000(引擎侧) | `wallclock_s×1000`(端到端) | **语义变化,需注明** |
| decode_tok_s | decode_tok_s | `timings.predicted_per_second` | 口径≈解码速度,基本等价 |
| ttft_ms | ttft_s×1000 | `first_token_s×1000` | — |
| finish_reason | finish 原值 | state(+error 摘要) | 损失 stop/length/cancel 细分;可选引擎扩展 |
| (丢失) | slot/pcie_share/ssd_share/draft_len/hit_rate | 无对应字段 | 展示层增强,非核算必需;hit_rate 可推导 |

**建议的引擎侧可选扩展**(一行级改动,TokenMonitor 按 monitor_api 版本选用):① monitor 记录补 `finish`(把 st 的 finish 原因带进来,恢复三值状态);② 响应加 `monitor_api` 版本号;③(可选)`fields=` 参数支持(若未来要更细的带宽控制)。

---

## 7. 敏感内容分析

### 7.1 哪些字段含敏感正文

| 字段 | 内容 | 敏感级别 | 出处 |
|---|---|---|---|
| `input` | **完整请求 JSON**:system prompt、全部对话历史、用户消息、工具 schema、多模态 part(含 base64 图片!) | **最高**(等于把客户端发给引擎的一切都存下来) | monitor.py:142-146(begin 时 json.dumps) |
| `output` | assistant 正文 | 高 | _eat 缓冲 |
| `reasoning` | 思考过程全文 | 高(可能含中间推理、代码草案) | _eat 缓冲 |
| `response` | 非流式原始响应 JSON body | 高 | monitor.py:334-363 |
| `tools` | 工具名/description(截 240)/参数 schema | 中(暴露内部工具拓扑) | monitor.py:19-22 |
| `tool_calls` | 工具调用参数(arguments 全文,截 131072) | 高(可能含业务数据) | _eat/_detail |
| `error` | 错误消息(可能含请求片段) | 中 | json()/finish |
| 其余(usage/timings/state/时间戳/http_status/*_truncated) | 纯数值/枚举 | 无 | — |

**引擎无任何服务端脱敏/过滤机制**(源码无 redact/mask 逻辑;所有字段原样保留,只有 131072 字符/字段的截断,monitor.py:18)。

### 7.2 能否用查询参数过滤掉正文?

- **不能按字段过滤**:`fields=` 不存在(§2.4 实测,未知参数被忽略)。
- **但列表模式就是内建的"只要 token/时间戳、不要正文"视图**:`_SUMMARY_SKIP` 恰好排除 6 个正文键(monitor.py:29)。**Channel A 的行落库可以直接吃列表摘要,正文一行都不碰**——这就是"敏感内容控制"的现成答案。
- 控制建议(按侵入性排序):
  1. **默认只拉列表**(无正文),正文按需/按开关拉(§6.4 已是此设计)——敏感部署可以永远不拉正文,引擎侧 deque 里仍有(内存 100 条上限,server 重启即清空,不持久);
  2. **request_content 表级开关 + 短保留**(§6.2):正文落库但 3–7 天滚动删除;
  3. **字段级选择**(只存 output+reasoning+tool_calls,丢 input/response):客户端拉全量后选择性落库即可实现(无需引擎改动);
  4. 引擎侧 `fields=` 参数(需改引擎):若未来要省"正文拉取"的带宽(207 KB→几十 KB),再考虑。
- **注意 TokenMonitor 自身的数据边界**:monitor.db 在 `%APPDATA%\TokenMonitor`(本机),正文落库即离开引擎进程;若部署环境对 DB 文件有同等敏感级别要求,侧表设计(§6.2)也让"整表加密/整表不备份/整表删除"成为可能。

---

## 8. 总结:Channel B 明细通道应该怎么设计

**Channel B 应以 /api/monitor 列表模式为唯一明细行源、以单条模式为一次性正文补充,在"只提交终态、每 id 一次、单源切换、侧表存正文"四条纪律下,做到不重复、不覆盖、不过载。**

具体地:**不重复**——r_NNNN 与 hex id 是两套不可去重的 id 空间(冻结文档 §12 的"按 id 去重"须修订),因此切换必须原子:Channel B 探测通过后 requests[] 立即停产行,由 100 条 deque(⊇ 12 条环形窗口)的首次全量拉取无缝接棒,每个请求恰好落一行(id=实例锚:hexid),采集器重启后的重拉靠幂等 REPLACE 兜底;**不覆盖**——只提交 completed/error 终态行,字段在终态一次成型且只增不减,INSERT OR REPLACE 退化为"同值重写",completed→generating 回退、非空→null、token 回退三种覆盖场景在源码与实测两个层面都被排除,正文侧表再加 COALESCE 守卫作为纵深防御;**不过载**——唤醒信号免费复用 1 s /metrics 轮询的 totals.requests 增量(有变化才拉,活跃期列表 3 s 一次、正文每新 id 一次且每周期 ≤8 个、单飞串行,空闲 5/30 分钟阶梯降频至 120 s),忙时引擎额外开销 ~6% 单核、突发带宽 ~37 KB/s,而 100 条窗口把明细丢失率从"943 丢 807"(audit-phase3-basalt.md:243)压到"75 分钟内的完成请求基本不丢";能力识别全自动(200+形状校验启用、404/401/漂移回退 requests[],参数能力靠未来引擎显式版本号而非猜测),正文作为可开关、可短保留、可字段裁剪的侧表存在,与瘦 request_log 解耦——这样 Phase 3.5 既补全了 request_log 的明细与正文,又不让 Channel A 的核算契约、聚合一致性与引擎负载付出代价。

---

## 附录 A:实测原始数据(2026-12-28 20:57–21:11,引擎忙时 in_flight=2)

- 列表:`GET /api/monitor` → 200,100 条,100,373–100,492 B,in_flight=2,capacity=100;states 分布 `generating=1-2, queued=0-1, completed=98`。
- 列表延迟 16 次:469.8(冷启动)/178.9/179.3/184.6/185.9/195.6/199.9/201.6/221.1/225.9/227.6/231.5/238.1/238.2/240.5 ms。
- `/status` 基线 6 次:31.5/31.6/32.5/33.3/34.7/36.1 ms。
- 单条 7 次:205,207–217,525 B,123.1/326.8/341.5/353.1/372.5/394.9/395.0 ms;input 字段 134,140–136,044 字符(.NET UTF-16 长度,对应 Python 131072 截断+代理对)。
- `/metrics` → 18,419 B,314.6 ms,requests=12(r_0547…r_0558),totals={since:1798449542, requests:558(20:57 时点), prompt:51,528,943, reused:49,549,486}。
- 参数忽略实验:`?fields=summary&limit=3&offset=5&since_id=abc&model=none` → 100 条,100,492 B(与基线同)。
- id 稳定性:间隔 0.5 s 两次列表,id 序列完全一致。
- 404:`?id=deadbeef0000` 与 `?id=<列表第 100 位 id,拉取时已被挤出>` 均 → 404 `{"error":{"message":"request not found"}}`。
- monitor.db(mode=ro,21:11):request_log 1047 行(completed 1046 / interrupted 1);engine_instances 2 行(1798427870-… 与 1798449542-…,commit 均 1c40dc310a);collector_checkpoints:新实例 seq=637、totals_requests=637、totals_prompt=57,093,158;usage_gaps 4 行;usage_hourly 21 时=84 请求/6,041,358 token,20 时=76 请求/8,131,681 token。
- 引擎进程:PID 13456,启动 2026-12-28 17:18:59;basalt.exe 与 serve/*.py 均 2026-12-24 16:28(运行=源码)。
- 启动参数(bat 全文核对):无 --api-key / --totals-file / --web-port / --config。

## 附录 B:源码引用索引(关键 file:line)

| 位置 | 内容 |
|---|---|
| lapilli\serve\monitor.py:17-22 | RECORDS=100、CHARS=131072、TOOLS/TOOL_PARAMS/TOOL_TEXT/TOOL_CALLS |
| lapilli\serve\monitor.py:29 | _SUMMARY_SKIP(列表排除的 6 个正文字段) |
| lapilli\serve\monitor.py:135-159 | begin():hex id(monitor.py:142)、started_at、input dump、tools |
| lapilli\serve\monitor.py:161-169 / 442-445 | clear()(删完成留进行中)/ 模块级 clear(services) |
| lapilli\serve\monitor.py:196-216 | finish():finished_at/wallclock_s、200 兜底、state=completed、timings 兜底(:212-215) |
| lapilli\serve\monitor.py:266-332 | _eat():流式捕获、usage 整体替换(:327)、first_token_s |
| lapilli\serve\monitor.py:334-363 | json():非流式 response/http_status/error/usage/timings |
| lapilli\serve\monitor.py:384-390 / 393-427 | _summary / _detail(正文物化) |
| lapilli\serve\monitor.py:430-440 / 447-458 | snapshot(持 monitor.lock)/ gather(合并排序、capacity) |
| lapilli\serve\handler.py:119-125 | WEB_PATHS 含 /api/monitor(分端口时 API 监听器无此端点) |
| lapilli\serve\handler.py:628-637 | _authorized()(api_key 可选) |
| lapilli\serve\handler.py:697-705 | /api/monitor 路由(唯一参数 id;404 语义) |
| lapilli\serve\handler.py:897 | POST /api/monitor/clear 路由 |
| lapilli\serve\handler.py:1283-1284 | monitor.begin 调用点(三协议共用) |
| lapilli\serve\service_core.py:49 | REQUESTS_SHOWN=12(/metrics requests[] 上限) |
| lapilli\serve\service_core.py:444-445 / 459 / 461 | history deque(500)/ requests_done=0 / Monitor / accounting=self |
| lapilli\serve\service_core.py:484-505 | load_totals():仅 --totals-file 时恢复 requests_done(:499-500) |
| lapilli\serve\service_finish.py:19 / 105 / 128-140 | st["started"](引擎开始读 prompt)/ requests_done+=1 / history.append(id=r_NNNN,:129) |
| lapilli\serve\router.py:611+ | unload():Service 留存 → Monitor 跨热重载保留 |
| lapilli\serve\router_status.py:85 / 112 | loaded_requests/requests 均 [:REQUESTS_SHOWN] |
| lapilli\serve\service.py:44-45 | 副本池共享 primary 的 history/monitor |
| TokenMonitor\internal\collector\basalt\metrics\requests.go:7-17 / 68-103 / 108-160 / 172-186 / 190-203 | 12 条窗口注释 / seen 去重 / 行 id 构造(:118)/ mapFinish / parseReqSeq |
| TokenMonitor\internal\storage\sqlite.go:76-95 / 194-212 / 238-259 / 388-406 / 478-501 / 784-794 | request_log schema / InsertRequests(OR REPLACE :194)/ insertRequestLogTx / CommitRequests / rowsBetween(显式列)/ Prune |
| TokenMonitor\internal\collector\basalt\polling.go:110-142 / 408-470 / 506-563 | pollMetrics 单飞 / Tick / queueRows+flushLocked |
| TokenMonitor\docs\PHASE3-ACCOUNTING-FREEZE.md:52 / 106 / 248 / 263 | totals 条件保留 / 已知偏差 / Q6 核验 / §12 列表模式裁定 |
| TokenMonitor\docs\audit-phase3-basalt.md:243 | 136 行 r_0778…r_0943(缺 840-869)、11,952,391 token |

*(全文完)*