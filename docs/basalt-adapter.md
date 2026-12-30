# Basalt(Lapilli)适配文档 — 第一阶段调研结果

> 状态:第一阶段**不实现**真实 Basalt 采集器,仅做接口调研与准备。
> 调研方式:只读探测本机运行中的引擎 + 阅读 GitHub 源码仓库 `chris83-dev/lapilli-v100`(HEAD `1c40dc3`,2026-12-27 时 version 0.10.0 / lapilli 0.17.0)。
> 红线:不得修改/停止运行中的引擎,不得改启动参数,不得发起推理请求。本调研只使用了 GET。

## 1. 引擎概览

- Basalt 是 Lapilli 的 V100 移植版:C++ 推理核心(`src/`、`include/basalt/`)+ Python serve 层(`serve/`)。
- 默认监听 `http://127.0.0.1:9091`;`--api-key` 可开启鉴权(`Authorization: Bearer KEY` 或 `x-api-key`;未配置 key 时端点开放)。
- OpenAPI 3.1 文档:`/openapi.json`(Swagger UI `/docs`、ReDoc `/redoc`,文档页无需鉴权)。

## 2. 已确认接口(全部实测返回)

### 2.1 `GET /metrics`(核心数据源,默认 JSON)

顶层键:`engine` `live` `requests` `best` `gaps` `started` `totals` `conversation` `experts*` `hardware` `hardware_static` `history` `models` `swap` `startup` `images` `models_rev` `update` `voice` `conversations` `galerie`。

| 节 | 关键字段(实测) | 用途 |
|---|---|---|
| `engine` | `model`("Qwen4-35B-A3B")、`max_context`(1048576)、`version`("0.10.0")、`lapilli`("0.17.0")、`batch_slots`(3)、`running`、`preempted`、`preemptions`、`quant`("NVFP4")、`kv`("int8")、`gpu_indices`([0])、`gpus`(PCI 地址)、`vram_free_mib`、`commit`、`started` | 当前模型/版本/并发槽位 |
| `live` | `state`("idle")、`prompt_tokens`、`generated`、`elapsed_s`、`tok_s`、`phase`、`prefill_tok_s_mean`、`load`(空闲时 null)、`queued`、`slots{total,active,queue_depth}`、`queue[]`、`kv{used_tokens,capacity_tokens}`、`preempted` | 实时推理状态(当前请求/阶段/速度) |
| `requests[]` | 最近 ~12 条:`{id:"r_2237", path, slot, time(unix), duration_s, finish("stop"), prompt_tokens, reused, output_tokens, prompt_ms, decode_tok_s, hit_rate, pcie_share, ssd_share, drafts_offered, drafts_accepted, ttft_s, draft_len}` | 请求级明细(近期窗口) |
| `totals` | **累计**:`{since(unix,引擎启动), requests, prompt, reused, written, prompt_ms, decode_ms, cost_*}` | 累计 Token 计数(今日统计的基础) |
| `hardware` | `gpus[]:{index,util,mem_used,mem_total,temp,power,power_limit,pcie_gen,pcie_gen_max,pcie_width,pcie_rx_mb,pcie_tx_mb,sm_clock,mem_clock,throttle,mem_used_peak,expert_slots,h2d_gbps,vram_parts{experts,kv,other}}`、`cpu`(%)、`ram_used`、`ram_total`、`disk_read_mb`、`disk_write_mb`、`disk_hist[]`、`cpu_ccd[]` | 硬件实时数据(引擎自带,~1Hz) |
| `hardware_static` | `gpus[]:{index,name("Tesla V100-PCIE-32GB"),bus}`、`cpu_name`、`cores`(48)、`threads`(96)、`driver`("582.99")、`cuda`("13.0") | 硬件静态信息 |
| `history` | `tok_s:[60]`、`prefill_tok_s_mean:[60]`、`experts_vram_s:[...]` — ~1Hz 滚动数组 | 实时速度曲线(约 1 分钟窗口) |
| `best` | `decode:{tok_s,id,time,output_tokens}`、`prefill:{tok_s,id,time,read_tokens}` | 历史最佳 |
| `startup` / `update` / `models` | `startup.state`("ready");`update{enabled,current,latest,url,published,newer}`;`models` 同 `/v1/models` | 状态/更新/模型 |

**Token 口径(实测数据得出,回答需求中的待确认项)**:`reused`(前缀缓存复用 Token)是 `prompt_tokens`(输入 Token)的**子集**;实际预填充 ≈ `prompt_tokens - reused`;`written` 为**输出 Token 累计**(非缓存写入——缓存前缀命中看 `reused`;service_finish.py:106-108 核验,详见冻结文档 §12-2)。`decode_tok_s`=生成速度,`prompt_ms`=预填充耗时,`ttft_s`=首 Token 时间。→ TokenMonitor 数据模型中 `CachedTokens ⊆ InputTokens`、`PrefillTokens = InputTokens - CachedTokens` 的假设在 Basalt 上成立;其他引擎口径仍需各自确认。

### 2.2 `GET /metrics?format=prometheus`

Prometheus 文本格式,指标前缀 `basalt_`(源码 `serve/prometheus.py`,文档 `docs/metrics.md`):
`basalt_requests_running`、`basalt_requests_waiting`、`basalt_request_slots`、`basalt_request_queue_time_seconds`(histogram)、`basalt_queue_refused_total{reason}`、`basalt_kv_refused_total{reason}`、`basalt_kv_cache_used_tokens`、`basalt_kv_cache_capacity_tokens`、`basalt_gpu_memory_used_bytes{gpu,name}`、`basalt_gpu_memory_total_bytes{gpu,name}`(每秒采样)、`basalt_requests_finished_total{finished_reason}`、高水位 `*_peak` 指标(引擎重启清零)、`basalt_resident_budget_requested_bytes`、`basalt_ram_experts_bytes`。
→ 未来若需拉取式采集可用此格式;第一阶段以 JSON 为主。

### 2.3 `GET /v1/models`

OpenAI 格式。`data[0]`:`{id, owned_by:"basalt", source:"preset", status:{value:"loaded"}, asleep, meta:{n_ctx}, architecture:{input_modalities}, reasoning:{supported_efforts,default_effort}, kv:{supported,default}, basalt:{gpus,gpu_ids,kv,slots,video}, context_length}`。

### 2.4 状态类端点

- `GET /health` → `{status:"ok", max_context, model, images, api_key:false, loaded, loading, service:"basalt", percent, swap}`(健康检查/连接测试首选)。
- `GET /slots` → 槽位数组:`[{id, n_ctx, is_processing, state:"idle", api, model, tok_s, generated, max_tokens, prompt_tokens, prefill_done, reused, ttft_s, draft_len, ctx_used, drafts_offered, drafts_accepted, started, path, prompt_ms, accept_pos[], accept_hist[], hit}]`(3 槽,逐槽实时状态)。
- `GET /status` → `{busy, queued, phase, prompt_tokens, generated, path, prompt_ms, decode_ms, decoded, max_tokens, slot, reused, model, run_windows, run_tokens, ...}`。
- `GET /props` → `{default_generation_settings, total_slots, model_alias, chat_template, modalities, models_autoload, is_sleeping, chat_template_caps, model_path, build_info, basalt:{version, capabilities[]}}`。
- `GET /v1/status` → 综合状态:`{service, model, loaded, loading, asleep, auto_load, engine, started, uptime_s, cache_max_tokens, context{native,max_positions}, concurrency{serving,requested,running,queued,preempted,preemptions}, dialects[], vision{enabled,available}, activity{requests,in_flight,last_request_at}, last_timings{cache_n,prompt_n,prompt_ms,prompt_per_second,predicted_n,predicted_ms,predicted_per_second,decode_windows,draft_n,draft_n_accepted,...}, vram, machine{at,gpu:{name,...}}}`。**`uptime_s` 与 `activity.requests` 是判断引擎重启/计数的可靠锚点。**

### 2.5 其他路由(源码 `docs/api.md` 确认,未逐一探测)

生成:`/v1/chat/completions` `/v1/completions` `/v1/messages` `/v1/responses` `/v1/messages/count_tokens`;分词:`/tokenize` `/detokenize`;控制:`/v1/load` `/v1/unload` `/sleep` `/wake` `/pause` `/v1/vram` `/v1/trace` `/v1/cache/clear` `/v1/answer_now`(第一阶段一律不调用);兼容:`/apply-template` `/api/v1/generate` `/api/extra/generate/stream` `/api/extra/tokencount`;页面:`/`(Lapilli 聊天页)、`/dashboard`(Basalt 内置监控页,HTML)。

## 3. 源码位置(仓库 `chris83-dev/lapilli-v100`)

- serve 层:`serve/monitor.py`、`serve/prometheus.py`、`serve/totals.py`、`serve/live.py`、`serve/handler.py`、`serve/handler_pages.py`、`serve/frontend.py`、`serve/router.py`、`serve/service_status.py`、`serve/web_port.py`
- 内置监控页前端:`serve/web/monitor.js`、`serve/web/lapilli-monitor.js`、`serve/web/app.js`
- C++ 侧:`src/program/serve/console_stats.hpp`、`include/basalt/models/qwen4exp/serve/usage_counts.hpp`
- 相关测试(字段口径参考):`serve/tests/test_metrics.py`、`test_monitor.py`、`test_totals_paths.py`、`test_totals_uptime.py`、`test_gpu_history.py`、`test_live_usage.py`、`test_kv_metrics.py`、`test_prometheus.py`、`test_web_monitor.cjs`

## 4. 第二阶段采集器设计要点(预留)

1. **轮询**:`GET /metrics`(JSON)每 `engine_interval`(默认 1s);硬件可复用同一响应(`hardware` 节),无需独立 NVML。
2. **今日统计**:引擎重启后 `totals` 归零 → 用 `totals.since` / `started` / `activity.started` 检测重启;重启后按"新引擎实例"重新累计,历史落库不受影响(每条记录带 `engine_instance_id` = since 时间戳)。
3. **请求记录**:`requests[]` 是最近 ~12 条的窗口,非全量 → 需按 `id` 去重增量入库;`finish`/`duration_s` 在请求完成后才可靠。
4. **实时速度**:`live.tok_s` + `history.tok_s[]`(60 点滚动);窗口 5m/15m/1h 需本地累积。
5. **并发**:`live.slots{total,active,queue_depth}` 与 `/v1/status.concurrency`。
6. **缓存**:`reused ⊆ prompt_tokens`(已实测确认);`live.kv{used_tokens,capacity_tokens}` 为 KV 容量。
7. **连接测试**:`GET /health`,2xx 且 `status=="ok"` 即在线;`api_key` 配置后加 `Authorization: Bearer`。
8. **断线处理**:连接失败标记 offline,保留最后快照与历史累计(显示"数据不可用",不清零)。

## 5. 待验证项(第二阶段)

- [ ] 引擎重启后 `totals.since` 变化的确切行为(未实测,依据 `test_totals_uptime.py` 命名推断)。
- [ ] `requests[]` 窗口大小与淘汰策略(实测 12 条,疑似固定)。
- [ ] `--api-key` 模式下 `/metrics` 是否需要鉴权(文档称文档页无需 key,状态端点未明说)。
- [ ] 多 GPU(`gpu_indices` 多个)时 `hardware.gpus[]` 的枚举完整性。
- [ ] `/metrics` 轮询 1s 的开销(18KB/次,预计可接受,需实测)。