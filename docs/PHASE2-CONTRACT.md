# Phase 2 实施契约(Basalt 真实采集)— 主代理冻结版

> 状态:实施阶段(C/D/E/F 并行)。本文档由主代理维护,是 Agent C/D/E/F 的唯一口径来源。
> 上游事实来源:Phase 1 调研(`docs/basalt-adapter.md`)+ Agent B 本机实测报告(2026-12-28,引擎全程处理真实业务流量)+ Agent A 源码分析(§9,已补)。
> 红线(用户指令 m02212,长期有效):禁止硬编码模型名/显卡/并发/上下文/缓存参数;禁止修改 Lapilli/Basalt 源码、启动参数、停启引擎、清缓存、占槽、自动发推理请求;禁止保存提示词/回答/思考内容;禁止外发业务数据。空闲期可等正常业务流量,无真实样本时明确区分真实验证与模拟验证。

## 1. 已冻结的公共类型变更(主代理已完成,落盘)

### internal/model/types.go
- `EngineStatus` 新增(全部可空,引擎未上报即为 null,绝不按参考配置填充):
  `LapilliVersion *string`(engine.lapilli)、`Quant *string`(engine.quant)、`KVType *string`(engine.kv)、`BatchSlots *int`(engine.batch_slots)、`InstanceSince *int64`(totals.since,引擎实例锚点,变化=引擎重启)、`Commit *string`(engine.commit)、`Preempted *int64`(累计抢占)。
- `RequestInfo` 新增(全部可空):`SlotID *int`、`FirstTokenMs *float64`(ttft_s×1000)、`PrefillMs *float64`(prompt_ms,单位待 Agent A 确认)、`QueueMs *float64`(引擎未直接上报则 null)、`DraftOffered *int64`、`DraftAccepted *int64`(语义待 A 确认:接受草稿是否计入 output_tokens;未接受候选绝不是用户输出)。
- `LiveState` 新增 `Queued *int`(live.queued)。
- `CollectionConfig` 新增 `SlotsIntervalMS int`(默认 1000);`PatchCollection` 对应新增。
- `SettingsPatch` 新增 `DemoMode *bool`(数据源切换:true=演示,false=Basalt 真实;nil=不变;仅回环客户端可改,服务端强制)。
- `TestDetail` 新增 `Capabilities []string`(测试连接时实际探测到的能力,如 ["health","models","metrics","slots","status"])。

### internal/config/config.go
- `DefaultSlotsIntervalMS = 1000`;`Default()` 的 `DemoMode` 改为 **false**(正式运行默认 Basalt;演示仅在用户明确选择后启用)。已有 config.json 保留用户原值(本机现为 demo_mode=true,验收时经设置切换)。
- `applyDefaults`/`ApplyPatch` 处理 slots_interval_ms(250–60000 校验同其他间隔)。
- `ApplyPatch` 处理 `DemoMode` patch。

### internal/api/handlers.go
- `Deps` 新增 `RealDB *storage.DB`(monitor.db;真实模式 usage/engine 历史查询用)与 `ReloadCollector func()`(数据源/引擎连接变更后重建采集器;单测可为 nil)。
- 新增 `h.demoMode()`(读 Cfg.Get().DemoMode)与 `h.activeDB()`(真实模式→RealDB,演示→DB;RealDB 为 nil 时回退 DB)。
- 所有响应 `DemoMode: true` 硬编码 → `DemoMode: h.demoMode()`;usage/overview 的 DB 查询 → `h.activeDB()`。
- `putSettings`:非回环 themeOnly 检查加入 `patch.DemoMode == nil`;`demo_mode/engine.base_url/engine.api_key` 变化时调用 `ReloadCollector()` 并在 note 追加"采集器已按新设置重建"。
- **待办(主代理)**:`engineTest` 重写为真实测试连接(见 §6);app.go 采集器热切换(CollectorHub.SwapCollector);docs/api-contract.md 同步;handlers_test.go engineTest 断言更新。

### 测试更新
- `internal/config/config_test.go`:TestDefaults 改为 demo_mode 默认 false、间隔断言含 1000/2000/1000;新增 TestDemoModePatch(patch 生效/nil 不变/持久化);TestValidatePatches 加 slots_interval_ms 越界两例。

## 2. Basalt 接口事实(Agent B 实测 + Agent A 源码,2026-12-28)

**鉴权(源码 handler.py:628-637 `_authorized()`)**:本机引擎未配置 API Key(`api_key:false`)故实测全部免鉴权;但采集器必须按"已配置 key"实现——key 非空时,除 `/health` 与静态页外的所有端点(`/metrics` `/slots` `/v1/models` `/v1/status` `/props` `/status` `/api/monitor` 等)都要求 `Authorization: Bearer <key>` 或 `x-api-key` 头,失败 401 `{"error":{"type":"authentication_error","message":"missing or wrong API key"}}`(security.py:48-58 常数时间比较)。key 为空 → 全放开。
**更正(Agent A)**:`serve/monitor.py` 实现的是 `/api/monitor`(请求转录视图,**含对话内容,隐私红线,禁止采集**);`/metrics` 的实现在 `serve/service_status.py` 的 `ServiceStatus.metrics()`(:254-298)。`/dashboard` 路由在 handler.py 内联(:691-696)。本地无 C++ 源码(engine.* 的 INFO 键由 C++ 侧 console_stats.hpp 决定,上游 src/program/serve/)。

| 端点 | 状态 | 说明 |
|---|---|---|
| GET /metrics | 200 JSON ~18KB | **主采集源**,23 个顶层键,~1Hz 更新 |
| GET /metrics?format=prometheus | 200 text | 57 个 basalt_* 指标族(含直方图),备用 |
| GET /slots | 200 JSON ~2.4KB | 槽位数组(本机 3 槽),每槽 22 字段 |
| GET /v1/models | 200 JSON | OpenAI 格式;data[] 与 models[] 内容重复取其一 |
| GET /v1/status | 200 JSON ~2.1KB | uptime_s/concurrency/activity/last_timings |
| GET /props | 200 JSON | 默认生成参数、total_slots、build_info、basalt.capabilities |
| GET /health | 200 JSON ~186B | 连接测试首选 |
| GET /status | 200 JSON | **禁用**:tail 字段含模型实时思考文本(隐私红线) |
| HEAD /dashboard | **501** | 服务器不支持 HEAD;GET / 返回 HTML(仅研究,不采集) |

### /metrics 关键节(实测结构)
- `engine`(55 键):model、version="0.10.0"、lapilli="0.17.0"、commit="1c40dc310a"、quant="NVFP4"、kv="int8"、max_context=1048576、batch_slots=3、spec=8、mtp_max=8、kv_resident=131072、conversation_cache_mib=98304、**running、preempted、preemptions**、started、gpu_indices、vram_free_mib、expert_* 等。
- `live`(13 键):state(实测 "idle"/"generating"/"reading")、prompt_tokens、generated、elapsed_s、tok_s(聚合解码速度,实测 122–184)、phase(人类可读字符串,如 "thinking")、prefill_tok_s_mean、queued、slots{total,active,queue_depth}、queue[]、kv{used_tokens, **capacity_tokens=null**}、preempted。
  - ⚠️ live.kv.capacity_tokens 实测为 null → KV 容量改用 engine.max_context 或 /v1/status.cache_max_tokens。
- `requests[]`:**环形缓冲,固定最近 12 条已完成请求**,新→旧。单条:`{id:"r_NNNN"(单调递增), path, slot(0..2), time(epoch秒,小数), duration_s, finish("stop"), prompt_tokens, reused, output_tokens, prompt_ms, decode_tok_s, hit_rate(null), pcie_share(null), ssd_share(null), drafts_offered, drafts_accepted, ttft_s, draft_len}`。无任何对话内容字段,可安全采集。
- `totals`(累计,12 键):`since`(=引擎启动 epoch,实例锚点)、requests、prompt、reused、written、prompt_ms、decode_ms、cost_*(未配置全 0)。
- `history`:60 点 ~1Hz 滚动:tok_s[]、prefill_tok_s_mean[]、slot_tok_s[3][]、gpus[1]{util,power,temp,mem_used,pcie_rx_mb,pcie_tx_mb}[]、cpu[]、disk_read_mb[]、disk_write_mb[]、experts_*。
- `hardware`:gpus[]{index,util,mem_used,mem_total(**字节**),temp,power,power_limit,pcie_gen,pcie_width,pcie_rx_mb,pcie_tx_mb,sm_clock,mem_clock,throttle,mem_used_peak,expert_slots,h2d_gbps(null),vram_parts{experts,kv,other}}、cpu(%)、ram_used/ram_total(**字节**)、disk_read_mb、disk_write_mb、disk_hist[60]、cpu_ccd[]。
- `hardware_static`:gpus[]{index,name("Tesla V100-PCIE-32GB"),bus}、cpu_name、cores、threads、driver、cuda。
- `best`:{decode{tok_s,id,time,output_tokens}, prefill{tok_s,id,time,read_tokens}};`gaps`(调度间隙统计);`experts`/`experts_live`(专家缓存);`conversation`(缓存统计:parked/bytes/evictions/restored…,无内容);`models[]`(与 /v1/models 同构);`startup`{state:"ready"};`update`;`images`;`voice`;`conversations`;`galerie`。

### /slots(实测 3 槽,每槽 22 字段)
`{id, n_ctx, is_processing, state("idle"/"decoding"), api, model, tok_s, generated, max_tokens, prompt_tokens, prefill_done, reused, ttft_s, draft_len, ctx_used, drafts_offered, drafts_accepted, started, path, prompt_ms, accept_pos[](各 draft 位置接受率), accept_hist[60], hit}`
- ⚠️ slot 计数字段(drafts_*、ctx_used)请求结束后**不清零**(残留/累计值);仅 is_processing=true 时活跃字段有意义。
- 实测:slot1 tok_s=82.0 generated=7219 prompt=98649 reused=91409 ttft=6.99;slot2 tok_s=61.7;slot0 idle(tok_s=0, ctx_used 保留 53335 缓存上下文)。

### /v1/status
`{service, model, loaded, loading, asleep, auto_load, engine="0.10.0", started(epoch), uptime_s, cache_max_tokens=1048576, context{native,max_positions}, concurrency{serving,requested,running,queued,preempted,preemptions}, dialects[], vision{enabled,available}, activity{requests(==totals.requests 同计数器), in_flight, last_request_at}, last_timings{cache_n,prompt_n,prompt_ms,prompt_per_second,predicted_n,predicted_ms,predicted_per_second,read_ms,read_per_second,decode_windows,draft_n,draft_n_accepted,at}, vram, machine{gpu{name,used_mib,total_mib,util_pct,temp_c,power_w},ram{used_gib,total_gib}}, models[], startup}`
- **uptime_s 只在 /v1/status**(/metrics 无 uptime,用 started 自算)。
- last_timings 实测:prompt_n=193(扣除缓存复用后的新增 prompt)、prompt_ms=337.6、prompt_per_second=571.7(=prompt_n/prompt_ms×1000)、read_ms=337.1、read_per_second=572.5、cache_n=44071、predicted_n=484、predicted_per_second=47.1、draft_n=292、draft_n_accepted=223。反映最近一条完成请求。

### 计数器更新时机(实测,决定吞吐算法)
- `totals.*` **仅在请求完成时阶跃**(探测期 requests 98→99→102→104,其余时刻恒定)。
- `live.generated`/`live.tok_s`/`live.kv.used_tokens` **逐 token 持续变化**(2s 间隔 +136~183)。
- `engine.running` 随负载 1↔2 变化;preempted/preemptions 空闲期恒 0。
- requests[] 长度恒 12(环形),id 单调递增(实测 6 分钟 +17 条 ≈2.8 req/min)。
- **推论:禁止用 totals 差分绘实时速度**(会出虚假峰值/平台);实时解码速度用 live.tok_s(引擎自算聚合值,实测≈各活跃槽 tok_s 之和)或 history.tok_s[];逐请求速度用 requests[].decode_tok_s(完成时)与 /slots[].tok_s(活跃时)。

### 隐私红线(实测警示)
- `/status` 的 **tail 字段包含模型实时思考文本** → TokenMonitor 一律不采集、不存储 /status(或采集时绝不读取 tail)。
- /metrics 与 /v1/status 全字段无对话内容(requests[] 只有计数器/timing;conversation 节只有缓存统计)→ 可安全采集。
- 落库/日志/测试样本不得包含提示词、回答、思考内容、API Key。

### 引擎重启/实例检测
- `totals.since` == 顶层 `started` == `/v1/status.started`(引擎启动 epoch,三处一致,实测 1798427870 ≈ 2026-12-28 11:17:50 +08,由 uptime_s=2623@12:01 交叉验证)。
- requests[].id 为 r_NNNN 单调递增;重启后回到 r_0001 → id 回退也是重启信号。
- 采集器实例标识建议:`engine_instance_id = <since>-<commit>-<started>`(落库 request_log.engine_instance_id;started=/metrics 顶层 started,epoch 秒。2026-12-28 修订:服务器重启后 totals.since 保留最早存档值、同 commit 时旧两段锚点跨实例冲突→REPLACE 覆盖旧实例历史行;加 started 后层级①重启必然换锚点。层级②引擎进程重启不重置 requests[] id 空间〔§3-8 源码分析:requests_done 仅服务器重启归零〕,无需加 gaps.engine_start)。

## 3. Token 口径(已确认部分 + 待确认部分)

### 已确认(实测数据)
- 单请求:`prompt_tokens`(逻辑输入,**包含** reused)、`reused`(前缀缓存命中,**是 prompt_tokens 的子集**,实测 53099/53016)、实际预填充 = prompt_tokens − reused(实测 83)。
- `output_tokens` = 输出生成 token。
- `totals.prompt/rewritten/reused` 为对应量的累计;`written` = 缓存写入(独立量,不属于输入口径)。
- **总 Token = 逻辑输入(prompt_tokens,含缓存)+ output_tokens;cached 作为子集单独展示**(用户指令:确认逻辑输入含缓存命中时如此;Baseline 已确认)。
- last_timings.prompt_per_second 按新增 prompt token 计算;read_per_second 按读取计算;两者语义不同,输入处理速度展示须标明口径。

### 已由 Agent A 源码确认(service_finish.py / service_core.py / totals.py / service_status.py)
1. ✅ `written`(=output/generated)**包含被接受的 MTP 草稿 token**(接受草稿是输出序列的一部分);被拒绝草稿不计入,单独走 drafts 计数。→ 未接受候选绝不是用户输出(红线满足)。
2. ✅ `totals` 仅在**请求完成时**记账(service_finish.py:_finish_request :88-150):requests_done+=1、totals["prompt"]+=seen、totals["reused"]+=last.reused、totals["written"]+=n(生成 token 数)、prompt_ms/decode_ms 累加、_save_totals() 写盘。生成中的实时计数在 status.generated,不进 totals。
3. ✅ `prompt_tokens` 包含 `reused`(三处证据:totals.py:113-124 成本公式、service_status.py:331 read=prompt−reused、service_core.py:167-192 cache_n=reused/prompt_n=prompt−cache_n)。
4. ✅ 取消请求:seen=prompt_tokens_seen(service_core.py:85-90)= 正常为全部 prompt tokens;仅 cancel 且引擎报 prompt_read 时 = min(len(ids), reused+read) → 取消也按部分 prompt 记账。
5. ✅ 多轮:seen 统计引擎实际处理的全量 prompt(含历史),非增量(基本确认,完整证据待追问 #5)。
6. ✅ 不同 API 协议共用同一记账点(所有协议完成都走 _finish_request)。
7. ✅ `totals.prompt_ms` 单位=**毫秒**(Prometheus basalt_prompt_seconds_total=totals.prompt_ms/1000 反推);last_timings.prompt_ms=337.6ms 对应 193 新增 token → 571.7 tok/s 自洽。requests[].prompt_ms 单位待追问 #1。
8. ✅ **totals 跨服务器重启保留**(每模型独立存档文件,totals.py:21-39;启动时 totals_add_saved() :64-75 合并;since 取最早存档值;每请求完成原子写盘 service_core.py:514-531)。`requests_done` 不持久化,服务器重启归零(service_core.py:445)→ requests[] id 从 r_0001 重来。引擎进程重启(服务器不重启):totals 不变、best 清空、XSLOT 计数重置。手动 POST /api/totals-reset(handler.py:1211-1224)清零全部。

### 已由 Agent A 追问确认(2026-12-28 12:19,全部带源码行号)
9. ✅ `requests[].prompt_ms` = **毫秒**,度量**本次请求实际新读 prompt 的时间**(缓存前缀不计入、不重读)。DONE 行 f[3] float ms(process.py:694-698 _parse_done);槽模式 _carry_run process_slots.py:167-173——几乎全缓存命中时为"图章级"极小 prompt_ms,**源码预期行为**(r_0102 的 0.6ms=读 83 个新 token 的计时戳)。Python 侧永远把 prompt_ms 与**新增 token**配对(service_core.py:172-181 prompt_n=prompt−cache_n)。**正确用法:prompt_per_second=(prompt_tokens−reused)/(prompt_ms/1000)**。与 totals.prompt_ms 同单位 ms(service_finish.py:106-108;prometheus.py:321 /1000→秒)。
10. ✅ `live.generated`/run_state = **单请求(最新一个)计数,非聚合**;idle 时全 None(busy=False → generated/prompt_tokens/elapsed_s/phase/prefill_tok_s_mean/tok_s 均 None;并行取最新 live_reqs 条,service_status.py:225-252)。每请求开始重置 0(service_finish.py:18-19)。
11. ✅ **reasoning token 计入 output_tokens/written**(子集,单独上报):n 对每个生成 token +1 不分通道(service.py:291,535);thinking_n 逐 token 按解析器状态分类(:318,537);usage 出口 completion_tokens_details.reasoning_tokens(api/openai.py:156)/output_tokens_details.reasoning_tokens(api/responses.py:919)。纯答案 token=completion−reasoning(如需)。
12. ✅ **工具调用 token 属于 output_tokens**(是):tool call 从生成流解析(output_parser.py:813);logprob 通道含 "tool"(api/logprobs.py:150);被截断的 call 丢弃文本但 token 已计入(service.py:596-597)。无单独剔除。
13. ✅ 多轮:`seen`=**全量 prompt(含全部会话历史),非增量**(service_finish.py:103;service_core.py:85-90 prompt_tokens_seen;ids 含历史 service_prompt.py:422-448)。唯一缩减=cancel 且引擎报 prompt_read → min(len(ids), reused+read)。多 pass 续写:记账按请求开始时的 prompt(service.py:586)。
14. ✅ `slot.generated` 与 `requests[].output_tokens` **同一量不同时点**:slot.generated=st["generated"] 实时镜像(service_status.py:175,182;service_prompt.py:498);requests[].output_tokens=完成时的 n(service_finish.py:131)。decode_tok_s 用 last["generated"](单 run;多 pass→st["decoded"] 总和,service_finish.py:44,61-62);n 是跨 pass 权威总量。
15. ✅ `live.tok_s` = **全部解码中请求的滑动窗口速率之和**:窗口 RATE_WINDOW_S=2.0s、最小跨度 RATE_MIN_SPAN_S=0.25s、回退 generated/max(0.25, now−first_token)(service_status.py:48-68;service_core.py:45,54);state≠"generating" 时 None(:250)。池取最忙副本;combined 多模型取和(router_status.py:71-85)。**引擎值本身即 2s 窗口聚合;采集器 3s 平滑仅作展示层。**
16. ✅ `prefill_tok_s_mean` = 引擎自报"**新读 token(排除缓存前缀)**平均 prefill 速率",busy 时透传、否则 None;引擎不发 PL/PP 行则 None(service_status.py:77-78,252;process_slots.py:145-153;process_control.py:627)。遥测变体仅"busy 且 first_token=None"时返回引擎值、否则 0.0(service_status.py:77-82)。
17. ✅ `gaps=None` 降级面:console_stats 未声明(process.py:473-497)或首条 XGAP 前(console.py:293-310)。依赖:XGAP→gaps 节+Prometheus decode_gaps_*;XMAP→experts_map/experts_live;XSLOT→槽行 accept_pos/accept_hist/hit+运行中 drafts。**不依赖 console(照常可用)**:totals/history/best/live/concurrency/kv;requests[].drafts_offered/accepted 来自 DONE 行 f[6]/f[7](process.py:704-705→service_finish.py:121,136);槽行 drafts 来自 slot_last(DONE 行)或引擎 slot_drafts 快照(service_status.py:146-154)。降级规则:**None 一律按"不支持"(字段缺省)处理,不当 0**;关闭间隙告警与专家地图面板;`gaps==null && experts_map==null` 一次性判定 console_stats 未开启。
18. ✅ 鉴权面(追问确认):key 配置后 /metrics /slots /v1/models /v1/models/<id> /v1/status /props /status /api/monitor 及 /api/*(logs/state-stream/engine-settings/images/voice 等)全部鉴权;免鉴权仅:静态页(/dashboard /api-monitor)、/health /api/health、/api/extra/version、/fonts/* /web/*、/openapi.json、/docs /redoc。采集器按 §2 实现 Bearer/x-api-key。

### 无法本地确认(不阻塞实现,字段映射表中标注"引擎上报,语义已确认,算法本地不可验证")
- r_0102 的 0.6ms 计时分辨率物理合理性(C++ DONE 行生成端 console_stats.hpp 本地不存在)。
- prefill_tok_s_mean 引擎内部均值算法(C++ 侧)。

## 10. 集成备忘(主代理维护)

### C↔D 冻结接缝(主代理裁定,2026-12-28)
- D 拥有 internal/collector/basalt/metrics/ 包,导出 type Engine(纯计算:不发 HTTP、不碰 DB、不依赖 C 的文件)。
- C 的 collector.go 声明消费端接口 type metricsEngine,方法名冻结(签名类型从 internal/model/types.go、internal/collector/collector.go、internal/storage/sqlite.go 推导):
  - OnMetrics(body []byte, now time.Time) (completed []<CommitRequests 行类型>, instanceChanged bool, err error)
  - OnSlots(body []byte, now time.Time) ([]model.RequestInfo, error)
  - Status() model.EngineStatus
  - Live() model.LiveState
  - Throughput() —— Collector.ThroughputWindow 返回的精确切片类型
  - Smoothed(now time.Time) (decodeTokS, prefillTokS *float64)
  - SystemHistory(...) —— Collector.SystemHistory 的精确签名/类型
  - Reset()
- D 实现 metrics.Engine 同名同签名;F 的测试以 Collector 对外行为为准;集成时主代理编译对账。
- 文件所有权:C=internal/collector/basalt/{client,collector,polling,reconnect,mapping}.go;D=internal/collector/basalt/metrics/**(含 metrics/*_test.go);F=internal/collector/basalt/*_test.go(采集器级);E=frontend/src/**;主代理=其余全部(app.go、handlers.go、types.go、config、storage、docs)。

### engineTest 重写(主代理,✅ 已完成 2026-12-28)
- 状态:已实施并通过测试——TestEngineTestEndpointDemo(先 PUT settings demo_mode=true 再沿用旧断言)+ TestEngineTestEndpointReal(全成功/认证失败/部分不可用/网络不可达/尚未就绪 五场景);go test ./internal/api 绿;全套件(除 basalt WIP)绿。
- 现状(已替换):internal/api/handlers.go 新增 probeTimeout/maxProbeBody/probeEndpoints/capLabel/probeOutcome + engineTest(分流)/engineTestDemo(旧路径)/engineTestReal(探测序列+分类+文案)/probeEngine/probeShapeOK/classifyProbeError/probeJSONObject/nestedString/firstModelID/firstNonEmpty。
- 现状:internal/api/handlers.go:524-573(Phase 1:仅探 /health + 演示文案);TestEngineTestEndpoint 在 internal/api/handlers_test.go:373-431(:400-401 断言 demo_mode=true——newTestEnv handlers_test.go:27-45 用 config.NewStore+Load→Default() 现为 DemoMode=false→该断言必失败,须拆 demo/real 两测);TestResult/TestDetail=internal/model/types.go:325-343(Detail.Version 为 string omitempty;Capabilities []string omitempty 已加);engineTestRequest=internal/api/dto.go:129-130(BaseURL string `json:"base_url"`);PatchEngine=internal/model/types.go:299-301(BaseURL/APIKey *string);原始 key 读取=config.Store.APIKey()(internal/config/config.go:222-224,内部用)。
- 新行为(§6):demo_mode=true→保留旧路径(仅 /health+演示文案,message 含"演示模式");真实模式→探测 /health→/v1/models→/metrics→/slots→/v1/status→/props(各 3s 超时、≤1MB 响应体、Content-Type application/json 校验、key 非空时带 Authorization: Bearer <key>);capabilities=实际探测成功的端点列表;失败分类:DNS/连接拒绝→网络不可达、超时→超时、401/403→认证失败(请在设置中核对 Key)、2xx 但结构不符/HTML→接口不兼容;/health 503 {"status":"starting"}→reachable=true、ok=false、"服务尚未就绪(可能在加载模型)";ok=health 2xx 且 status=ok;detail.Version 优先级 /props basalt.version→/metrics engine.version+lapilli(§9.7);部分能力→message 指明不可用功能(实时指标/推理槽位/模型列表/服务状态/引擎参数)。
- handlers_test.go 更新:✅ 已完成——TestEngineTestEndpointDemo(先经回环 PUT /api/v1/settings {"demo_mode":true} 再沿用旧断言)+ TestEngineTestEndpointReal(假 Basalt 引擎全端点→成功文案+capabilities;配错 key→401 认证失败;/metrics 返回 HTML→部分不可用;关闭端口→网络不可达;/health 503 starting→尚未就绪)。go test ./internal/api 绿。

### 真实引擎形状验证(主代理,2026-12-28 只读探测 127.0.0.1:9091)
- 六端点全部 200 application/json:/health {"status":"ok","model":"Qwen4-35B-A3B","api_key":false,"loaded":true,...};/v1/models {"object":"list","data":[{"id":"Qwen4-35B-A3B",...}]};/metrics 顶层含 engine/live/totals/requests/best/gaps/started/hardware/... ,engine.version="0.10.0";/slots 为数组([{id,is_processing,state:"decoding",tok_s,generated,...}],探测时正在解码);/v1/status 对象;/props 顶层含 build_info/basalt,basalt.version+basalt.capabilities 存在。
- 结论:engineTest 的 probeShapeOK 形状假设全部与真实引擎兼容;引擎未设 API Key(api_key:false)→ 认证分类路径在本部署不触发;§9.7 版本优先级 /props basalt.version 可用。

### CollectorHub 热替换(主代理,✅ 已完成 2026-12-28)
- internal/collector/collector.go 新增 SetCollector(c Collector):停旧环→换采集器→清空快照(数据源切换不得残留旧状态)→按原 Start 参数重启环(hub 身份不变,api.Deps.Hub 与 SSE 快照函数无需改)。
- 环内 Tick 与全部委托方法(ThroughputWindow/SystemHistory/EngineStatus/RequestList/SystemStatus/LiveState/Today)改为读锁下取 collector(SetCollector 安全);Start 记忆 startCtx/intervals。go vet + api/server/mock 测试绿。
- app.go 集成(待 C/D 交付后):ReloadCollector = 按 demo_mode/base_url/api_key 新建 mock 或 basalt 采集器 → hub.SetCollector;api.Deps 补 RealDB=monitorDB + ReloadCollector;monitor.db 纳入保留期清理。

### D 交付:map 纯计算包(✅ 已验收 2026-12-28,主代理复跑 gofmt/vet/48 测试全绿)
- internal/collector/basalt/metrics/:engine.go(冻结接缝 8 方法+三层重启检测+metricsDoc 全节指针容错)、counter.go(六字段复位安全差分)、throughput.go(SampleRate/PrefillRate+1h 环+3s 线性衰减+系统历史环 MB 换算)、requests.go(requests[] 环形窗口差分+RequestLogRow 映射)、slots.go(/slots→[]model.RequestInfo,is_processing 门控+phase 映射)+5 测试文件 48 测试函数。依赖仅 internal/model+internal/storage。
- 导出 API:NewEngine() *Engine;OnMetrics(body,now)(completed []storage.RequestLogRow, instanceChanged bool, err);OnSlots(body,now)([]model.RequestInfo,error);Status() model.EngineStatus;Live() model.LiveState;Throughput()/ThroughputWindow(window) []model.ThroughputPoint;Smoothed(now)(decodeTokS,prefillTokS *float64);SystemHistory(metric,window,gpu) []model.HistPoint;Reset();InstanceID() string;LostRequests() int64;SampleRate(prev,cur,dt)(rate,ok);PrefillRate(promptTokens,reusedTokens,promptMS)(float64,bool);常量 MetricGPUUtil/MetricGPUMem/MetricCPU/MetricMem。并发安全(收集器写/HTTP 读,冒烟测试覆盖;-race 本机无 gcc 不可用)。
- 数学验收:D 自带 TestSampleRateMathAcceptance(累计 1000→1150、Δt=1.5s→恰好 100 tok/s)+TestEngineMathAcceptance(live.tok_s 缺失经 reset-guarded generated 差分,环点=恰好 100)。
- 裁定记录(主代理→D,2026-12-28):① ID 冲突采纳扩展方案——锚点 `<since>-<commit>-<started>`(§3/§196 已修订),D 实现中;层级②不加 gaps.engine_start(requests[] 服务器侧,引擎进程重启不重置 id 空间,防御性重发幂等安全)。② C 每 poll 调 OnMetrics/OnSlots、OfflineSince/LastError 归 C——确认。③ LostRequests:C 值增长记 warn 日志,不进 API 面。④ prefill 回退(完成时采样 (prompt−reused)/(prompt_ms/1000))——采纳,符合 §3-16 真实时间戳意图。⑤ history.tok_s 不解析——正确(规则 G)。①② 设计说明(is_processing+idle→PhaseWaiting;live 缺失→nil)——采纳。
- D 自检修复 3 个实现 bug(Live().DecodeTokS 漏赋值、Reset() 覆盖互斥锁致 fatal、systemRings.history flat 指标查找分支错误),均有测试锁定。
- F 已同步 ID 格式变更通报(2026-12-28)。

## 4. Basalt 采集器设计(internal/collector/basalt/)

### 文件所有权(并发红线:每文件唯一负责人)
- **Agent C**:`client.go`(HTTP 客户端)、`collector.go`(实现 collector.Collector)、`polling.go`(轮询调度)、`reconnect.go`(断线退避)、`mapping.go`(原始 JSON→model 映射,§3 待确认项以 TODO 标注)。
- **Agent D**:`metrics/` 子包(纯计算,可单测):`counter.go`(累计计数器复位安全差分+重启检测)、`throughput.go`(吞吐计算:差分/单调时钟/3s 加权平滑/空闲归零/离线 null)、`requests.go`(requests[] 环形窗口差分:按 id 去重、完成检测、槽位复用安全、短请求不丢失判定)、`slots.go`(槽位→RequestInfo 活跃态聚合)。D 同时拥有 `metrics/*_test.go`。
- **Agent F**:`internal/collector/basalt/*_test.go`(采集器级 30 场景 httptest 套件,夹具用本文档 §2 实测结构;脱敏)。**F 不写 metrics/ 子包测试,D/C 不写采集器级测试文件。**
- **主代理**:collector.go 的 CollectorHub.SwapCollector、app.go 热切换、handlers.go engineTest 重写、集成、构建、验收、docs/basalt-adapter.md Phase 2 更新。

### Collector 接口(不变,internal/collector/collector.go:35-59)
`Name() / Start(ctx) / Stop() / Tick(now) []Event / Snapshot() / EngineStatus() / RequestList() / SystemStatus() / LiveState() / Today() / ThroughputWindow(d) / SystemHistory(metric,window,gpu) / SetIntervals(fn)`
- Basalt 采集器在 Tick 内:每 engine_interval 拉 /metrics(+按需 /v1/status);每 slots_interval 拉 /slots;模型基础信息(/v1/models、/props)连接成功时+模型变化/重连时刷新。
- SystemStatus() ← /metrics.hardware+hardware_static(无需 NVML);SystemHistory ← 采集器本地累积环(gpu_util/gpu_mem/cpu/mem,1h 有界)。
- Today() ← monitor.db 当日 request_log 聚合(activeDB);**首次连接不得把引擎历史累计(totals)写入今日用量**(用户红线)。
- ThroughputWindow ← 采集器本地 1h 环(每 tick 一点,真实时间戳)。

### 吞吐算法(用户指令 A–G 的落地)
- A 当前总生成吞吐:`live.tok_s`(引擎聚合值;实测≈活跃槽 tok_s 之和)为原始采样;采集器侧做最近 3s 加权平滑供概览显示;趋势图保留每秒真实点。**不得用 totals 差分**(仅完成时更新)。备用:history.tok_s[](引擎 60 点)。
- B 单请求速度:/slots[].tok_s(is_processing=true 的槽,逐槽独立,不跨请求/槽复用基线)。
- C 多并发总吞吐:live.tok_s 即统一窗口聚合(或 Σ 活跃槽 tok_s);禁止相加不同窗口的历史平均。
- D 输入处理速度:prefill_tok_s_mean / last_timings.prompt_per_second(新增 token 口径,展示标注);缓存命中不虚增。
- E 请求平均生成速度:requests[].decode_tok_s(完成时)/ output_tokens÷有效生成阶段耗时。
- F 服务端端到端输出速度:output_tokens÷duration_s(标注含排队/预填充/解码;不得称 Harness 客户端速度)。
- G 平滑:原始采样+最近 3s 加权;禁止随机平滑/伪造/插值;空闲 0 tok/s;离线 —(null)。
- 数学验收:累计 1000→1150、时间差 1.5s → 100 tok/s(不是 150)。

### 断线恢复与重启
- 连接状态:connecting/online/partial/unavailable/auth_failed/timeout/incompatible/reconnecting(映射到 EngineStatus.Online+LastError,前端显示对应文案)。
- 连续失败退避:1s/2s/5s/10s/15s(封顶);恢复回正常频率。
- 重启检测(Agent A 源码三层):① 服务器进程重启=`started`(Service.started_at)变化(totals.requests 归零、requests[] 清空、id 从 r_0001 重来,但 totals.prompt/reused/written 经存档保留、since=最早存档);② 引擎进程重启=`gaps.engine_start` 变化(started 不变、best 清空、XSLOT 重置、totals 不变);③ `totals.since` 变化=实例锚点更新。采集器比对 started+gaps.engine_start+totals.since 三者。**容忍"保留式重启"(计数器可能保留或归零)与 /api/totals-reset 清零:当前值 < 上一值 → 视为复位(基线=当前值,不产负增量、不当溢出);since 变化 → 新 instance_id;不清空已落库历史;不把引擎历史累计写入今日用量。**
- 断线期间:保留最后快照与历史累计,显示"数据不可用/—",不清零、不伪造速度。
- 防轮询重叠:单飞(in-flight 请求完成前不发起下一次);防重复启动:Start 幂等。
- HTTP:Keep-Alive、超时(metrics 3s/slots 3s/props 5s)、限制响应体(≤1MB)、非 2xx/HTML/非法 JSON/字段类型变化 → 部分不可用(能力降级,不全盘失败)。

### 请求识别与短请求
- 活动请求:以 /slots 活跃槽为主(is_processing、started、id 组合),requests[] 环形窗口为完成事件源。
- 完成检测:requests[] 出现新 id → 落库(monitor.db CommitRequests,engine_instance_id=<since>-<commit>);窗口仅 12 条 → 采集间隔内完成数 >12 时存在丢失风险,**文档明确标注限制**,不得假设每秒轮询能捕获所有历史请求。
- 槽位复用:同 slot id 不同请求以 (slot, started, requests.id) 组合识别;无法可靠识别时标注 phase=unavailable,不强行合并。
- 活动列表仅活动请求,完成及时移出;双槽同生成/一生成一预填充/一生成一排队/中途取消/小于采集间隔的短请求 → F 的测试场景覆盖。

### 持久化(monitor.db,storage 层已就绪)
- 已完成请求 → `storage.DB.CommitRequests(rows, refreshDates)`(事务内 request_log+daily_usage 一致,contract §3.1)。
- RequestLogRow 映射:ID=requests[].id(带实例前缀防跨重启冲突: `<since>-<commit>-<started>:r_NNNN`,2026-12-28 修订见 §3 实例标识条)、EngineInstanceID、Model、StartedAt=time×1000、EndedAt=StartedAt+duration_s×1000、Status=completed/interrupted/failed(finish 映射)、InputTokens=prompt_tokens、OutputTokens=output_tokens、CachedTokens=reused、PrefillTokens=prompt−reused(派生,按 contract §3.3 不作真理)、TotalTokens=Input+Output、DurationMs、DecodeTokS、FinishReason。
- 今日用量=monitor.db 当日聚合;跨午夜 RefreshDailyUsage(今天+昨天);Prune 已接线(app.go)。
- 模拟数据永不写入 monitor.db(严格分离,Phase 1 红线延续)。

## 5. 前端契约变更(Agent E)

- `frontend/src/api/types.ts` 同步 §1 全部新增字段(EngineStatus/RequestInfo/LiveState/CollectionConfig/SettingsPatch/TestDetail)。
- 设置页:数据来源选择(Basalt 默认/演示模式,经 PUT settings demo_mode);采集间隔(引擎/硬件/槽位);**测试连接按钮**→ POST /engine/test {base_url?}:成功显示"连接成功 Basalt · <model> 已识别实时指标和推理槽位";部分能力→提示部分功能不可用;失败→真实原因(网络/401/403/超时/接口不兼容)。测试连接不影响正式采集基线、不提交推理。
- 概览页:真实模式渲染引擎信息(模型名/版本/lapilli/量化/KV 类型/并发/上下文/KV 用量/运行时长——全部来自实测字段,不可得显示 —);当前请求列表(槽位/阶段/输入/缓存/已生成/当前速度/已运行);实时趋势(解码/输入吞吐,3s 平滑概览值+真实点趋势图);离线态(在线/离线/部分可用/重连中文案);**演示徽章仅 demo_mode=true 显示**。
- 真实/演示隔离:真实模式推理数据全部来自 Basalt;未接入硬件数据显示"暂未采集"或 —;无历史数据显示真实可用范围或"暂无数据";禁止真实速度配模拟 GPU/模拟数据写正式库/正式模式随机模型名/把引擎启动以来统计称今日统计。
- stores/engine.ts:数据源切换(settings_changed)时重置吞吐环与请求列表(避免演示数据混入真实曲线);SSE 单例/重连/快照恢复逻辑不变;新客户端取得趋势缓存(服务端 ThroughputWindow 不变)。
- 布局回归:390×844、768×1024、1440×900 × 真实模式在线/离线/部分可用;保持 Phase 1.5 视觉,不新增一级菜单/不增大堆 KPI。
- 文件所有权:frontend/src/** 全部归 E;E 不改 Go 代码。

## 6. 测试连接(Agent 主代理负责 handlers.go 重写)

POST /api/v1/engine/test {base_url?}(缺省用配置值;带配置的 API Key 若存在):
- 探测序列(只读 GET):/health → /v1/models → /metrics → /slots → /v1/status(→ /props 可选)。
- TestResult:{ok(health 2xx 且 status=ok), reachable, demo_mode(当前模式), message, detail{status,model,version,capabilities[]}}。
- capabilities:实际探测到的端点列表(如 ["health","models","metrics","slots","status"])。
- 失败分类:DNS/连接拒绝→网络;401/403→认证失败;2xx 但 JSON 结构不符→接口不兼容;超时→超时。
- 演示模式:保持现有行为(demo_mode=true + 演示提示)。
- 测试连接不改变采集基线(纯探测,无状态)。

## 7. Agent F 测试场景(30,httptest 假引擎,夹具脱敏)

正常:1 空闲 2 单请求生成 3 双请求并发 4 预填充阶段 5 等待队列 6 短请求(<采集间隔) 7 取消 8 槽位复用 9 完成落库 10 速率数学(1000→1150/1.5s=100)。
异常:11 离线 12 重连恢复 13 引擎重启(since 变化) 14 计数器归零/回退 15 计数器缺失 16 401 17 403 18 404 19 500 20 超时 21 非法 JSON 22 HTML 响应 23 字段类型变化。
配置:24 频率修改热更新 25 模式切换(demo↔basalt 重建) 26 多客户端共享采集 27 重复快照幂等 28 非等间隔采样(单调时钟)。
口径:29 累计仅完成时刷新(不得绘实时峰值) 30 首次连接大量历史累计(不写入今日用量)+长断线恢复。
另:前端布局回归(E 负责执行,3 视口 × 真实模式三态)。

## 8. 验收(主代理,真实引擎)
- 连接 http://127.0.0.1:9091 真实读取;输出脱敏字段映射表(指标/接口/字段/真实示例值/单位/计算方式/验证状态)→ 更新 docs/basalt-adapter.md Phase 2 章节。
- 对照内置 Dashboard/监控接口/引擎日志;验证模型/最大并发/上下文长度/生成速度合理性/实时吞吐/输入输出不重复计算/缓存不重复计算/空闲归零/当前与已完成请求区分。
- 无运行业务请求时标记"等待正常业务流量验证",不得自编测试业务。
- 交付:EXE 重编(旧版运行中先核实进程身份再正常关闭)、basalt-adapter.md、接口列表、字段映射表、Token 口径结论、吞吐计算方式、真实模式概览/设置截图、测试结果、尚未支持字段、无法实现的功能、下阶段每日统计技术建议。

## 9. Agent A 源码级结论(serve/ 本地源码,2026-12-28;文件:行号)

### 9.1 路由与鉴权
- 无路由表:handler.py do_GET(:649 起)/do_POST(:881 起)按 path 精确匹配分发;server.py 为 http.server 封装。
- 鉴权 handler.py:628-637 `_authorized()`:key 空→全放开;否则 `Authorization: Bearer <key>` 或 `x-api-key`;security.py:48-58 key_matches 常数时间比较(latin-1/utf-8 双形式)。401:`{"error":{"type":"authentication_error","message":"missing or wrong API key"}}`。变更类 POST 额外要求同源 JSON(handler.py:79-98 OWN_PAGE_ROUTES;handler_pages.py:93-110 _own_page)。
- GET 端点(路径:handler.py 行号|鉴权):`/metrics` :706-735|是(JSON 或 Prometheus 内容协商;?model= 选模型);`/api/monitor` :697-705|是(monitor.py gather();?id= 单条全量;**含对话内容,隐私红线**);`/status` :812-837|是(tail 含思考文本,隐私红线);`/v1/models` `/models` :840-844|是;`/props` :848-850|是(handler_pages.py:23-57);`/slots` :861-863|是(router.slot_rows(router.shown()) 扁平数组);`/v1/status` :864-869|是;`/health` `/api/health` :791-811|**否**(200 {status:"ok",max_context,model,images,api_key,loaded,loading,service:"basalt",percent,swap,extra_fields};无服务→503 {status:"starting"}+Retry-After;--health-loading→503 loading;无版本字段);`/api/extra/version` :838-839 固定兼容串 {"result":"KoboldCpp","version":"1.122.1-basalt-raw"} **勿用**;`/`、`/dashboard`、`/api-monitor` :691-696|否(静态字节+CSP);POST_ONLY_PATHS :49-53 GET→405;NOT_IMPLEMENTED_FAMILIES :58-63→501。
- 多模型:/metrics、/props 支持 ?model=;/v1/models 列全部(router.py:321-361,行含 id/status{value:loading|loaded|unloaded|failed}/parked_mib/running/queued)。

### 9.2 /metrics 实现链与结构
- 链:handler.py:706-735 → router.metrics(shown, combined=name is None, full_map=qs.experts=="full")(router_status.py:33-99)→ ServiceStatus.metrics()(service_status.py:254-298)。
- 顶层键(service_status.py:286-298 + router_status.py:98-99):[slots 仅 include_slots=True;**HTTP /metrics 默认不含**], engine, live, requests, best, gaps, started, totals, conversation, experts_map, experts_live, experts, hardware, hardware_static, history, models, swap, startup, extra_fields(loaded_models/queue_limits/paused), page_extras(images/models_rev/update/voice/conversations/galerie), engine.gpu_indices。peaks 键仅 Prometheus 抓取注入(prometheus.py:114-125)。
- 池模式(router_status.py:41-63):live 取最忙副本(LIVE_ORDER :9),slots/kv/queued 求和,加 replicas:[{gpu,state,queued,tok_s,load}]。combined 多模型(:71-85):live.tok_s 为全体之和,加 live.models[]、loaded_requests[]。
- engine 节(:277-279):{model, max_context, **info, lapilli:"0.17.0"(固定,serve/__init__.py:5), spill:{experts,total,bytes}, expert_total, gpu_indices};info=引擎 INFO 行(process_lines.py:36-42 key=value 解析,整数转 int)+ Python 补充:version(process.py:313-316 BUILD.json 兜底;:438-440 INFO engine= 优先,可能 None)、batch_slots_asked/granted(:444-445)、vram(process_control.py:386)、preempted/preempted_slots/preemptions、elastic_kv_ceiling、console_stats、spill_*、cards/peer_slots/cpu_l3(console.py:458-468)。其余 info 键由 C++ INFO 行决定(本地无 C++ 源码)。
- live 节(:269-272;run_state :225-252;slot_stats :84-93;kv_cells :196-208):{state, prompt_tokens, generated, elapsed_s, tok_s, phase, prefill_tok_s_mean(busy 时才有值), load(加载进度), queued, slots:{total,active,queue_depth}, queue:[{api,model,prompt_tokens,waited_s}], kv:{used_tokens,capacity_tokens}, preempted};state ∈ loading|reading|generating|unloaded|asleep|idle(:234-245,优先级 loading>reading>generating>unloaded>asleep>idle;reading=busy 且无 first_token 且无副本解码)。
- requests 节(:287):hist[::-1][:12](REQUESTS_SHOWN=12 service_core.py:49;history deque maxlen=500 :444);单条(service_finish.py:127-138):{gpu(仅池), id:"r_%04d", path, slot, time(开始 epoch), duration_s, finish, prompt_tokens, reused, output_tokens, prompt_ms, decode_tok_s, hit_rate, pcie_share, ssd_share, drafts_offered, drafts_accepted, ttft_s, draft_len}。
- best 节(:323-337):门槛 BEST_MIN_OUT=256、BEST_MIN_READ=4096、BEST_MAX_READ_TOK_S=200000(service_core.py:50-54);引擎重启即清空(:316-321)。
- gaps 节(:288;console.py:293-310):XGAP 解码间隙告警 {v,enabled,bar_ms,counts{},gap_max_ms,last[],slots{},decode_busy_s,decode_tokens,engine_start};**engine_start=引擎进程启动 epoch(重启检测关键)**;首条 XGAP 前 gaps=None(:296-299)。
- started(:289):int(self.started_at)=Service 构造时刻(service_core.py:456)。
- totals 节(:261-264):{since, requests, prompt, reused, written, prompt_ms, decode_ms, cost_*}(cost 由 totals.py:113-137 totals_with_cost 附加)。
- conversation 节(:290):engine.conversation=会话缓存统计(parked/bytes/evictions/refused/locked_mib/disk_* 等,键名见 prometheus.py:365-451);page_extras 的 conversations=页面会话列表视图(router.py:368-381)。
- hardware/hardware_static/history(:297-298):hardware_view(console.py:471-499)={gpus:[{name,mem_used,mem_used_peak,mem_total,util,temp,power,expert_slots,vram_parts:{experts,kv,other}}], ram_used, ram_total, ram_parts:{experts,page_cache,other}, cpu_ccd, h2d_gbps};hardware_static=telemetry 静态;history=util/telemetry.py:393-404(SERIES=speeds+cpu+disk_read_mb+disk_write_mb,GPU_SERIES=util/power/temp/mem_used/pcie_rx_mb/pcie_tx_mb,:260-264)。
- 数据来源:引擎只发控制台行 INFO(状态事实)/XSLOT/XMAP/XGAP(统计);服务器向引擎 stdin 写一次 "STATS\n"(process.py:482-497,每进程一次;引擎须 READY 后 INFO console_stats=1 声明,:473-480;BASALT_CONSOLE_STATS=0 禁用)。C++ 生成端 console_stats.hpp 本地未找到(上游 src/program/serve/)。

### 9.3 槽位生命周期(源码)
- GET /slots(鉴权)扁平数组:router.slot_rows(svc)(router_status.py:27-31)→ 非池 svc.slot_table()[0](service_status.py:101-194);池各副本行 id 加偏移(:23-25)。**/slots 不含等待队列;队列在 /metrics live.queue**。
- 行字段(service_status.py:163-170):{id, n_ctx, is_processing, state, api, model, tok_s, generated, max_tokens, prompt_tokens, prefill_done, reused, ttft_s, draft_len, ctx_used, drafts_offered, drafts_accepted, started, path, prompt_ms, accept_pos, accept_hist, hit};state ∈ **idle|prefill|decoding|preempted**(:163,181,191-192)。状态机:idle→(请求入槽)prefill(first_token=None,读 prompt)→decoding(首 token 后)→结束回 idle(**空闲槽保留上一请求的 ctx/drafts 数值**)。preempted=KV 被挤到 RAM(info.preempted_slots :137-138,191-192)。
- prefill_done=已读 prompt token(含缓存前缀,:177);ctx_used=prompt+generated(:183);draft_len=窗口平均 draft 长度(:186);tok_s=该请求速率(:182)。
- 槽位归属:引擎有 slot_view(process_slots.py:533-540,每批槽 {owner:thread|None, held:tokens})按 owner 对号入座;否则最老运行中请求占前 active 行(service_status.py:109-131)。会话身份(x-session 类头)→slot_owner 映射,会话留在其 KV 所在槽(process.py:458-464);slot_held/slot_used/slot_epoch(process.py:452-456);_batch_ids 跨重启唯一批号(process.py:290)。
- 请求标识:history id=r_%04d(requests_done 计数,service_finish.py:129);/api/monitor id=uuid4().hex[:12](monitor.py:135-159);客户端可发自定义 x-client-request-id(lapilli.js:3704),/v1/answer_now 用它中断(live.py:83-96;409 not_thinking/404 unknown)。

### 9.4 /v1/status(源码)
- handler.py:864-869:{**shown().v1_status(), models, swap, startup, **extra_fields}(无服务时仅 {"service":"basalt"})。v1_status 全文 service_status.py:348-395。
- concurrency.running=active−preempted(scheduler :339-346);activity.requests=requests_done+busy;in_flight=busy+queued。
- last_timings=上一完成请求 llama.cpp 风格 timings(request_timings,service_core.py:167-192):{cache_n, prompt_n, prompt_ms, prompt_per_token_ms, prompt_per_second, predicted_n, predicted_ms, predicted_per_token_ms, predicted_per_second, [read_ms, read_per_second], [decode_windows, decode_window_tokens], [draft_n, draft_n_accepted], at}(at 由 service_finish.py:143-144 附加)。prompt_n=prompt_tokens−cache_n(实际新读)。

### 9.5 内置 Dashboard(采集节奏参考)
- serve/web/ 完整:index.html、lapilli.html、app.js、chat.js、topbar.js、monitor.js(22KB)、lapilli-monitor.js(99KB)、lapilli.js、console-kit.js、console-panes.js、bench.js、i18n-*.js、lapilli.css、fonts/。/dashboard 与 /api-monitor→index.html;/→lapilli.html(handler.py:691-696,无鉴权)。
- lapilli.js(主聊天页):**每 1s 轮询 /metrics**(Experts 标签 ?experts=full,:1338-1348);401 提示加 key(:1349-1358);**用 mesures.started 变化检测服务器重启**(:1364-1367);另 fetch health(:191)、props(:209)等。
- lapilli-monitor.js(监控视图):fetch slots(:556,仅该节打开时)、api/logs?after=(:742);:598-599 注释明确 /slots 与 /metrics 读取顺序一致性问题(响应结束后 slots 可能仍显示 decoding)。
- monitor.js(旧转录视图):fetch api/monitor(:49)——**含对话内容,禁止采集**。topbar.js:唯一 SSE api/state/stream(:332)。
- 结论:官方节奏=1s /metrics + 按需 /slots;重启检测用 started——TokenMonitor 采用同一组合。

### 9.6 Prometheus(prometheus.py)
- 触发:?format=prometheus|prom|openmetrics 或 Accept 协商(handler.py:714-729;prometheus.py:141-162);CONTENT_TYPE="text/plain; version=0.0.4; charset=utf-8"(:11);渲染 render_prometheus(prom_entries(router,svcs))(:114-125,232-544);每模型标签 model_name,硬件另带 gpu,name。
- Token 计数(源=totals,:284-290):basalt_prompt_tokens_total(=totals.prompt 含缓存)、basalt_generation_tokens_total(=totals.written)、basalt_prefix_cache_hit_tokens_total(=totals.reused)、basalt_prefix_cache_query_tokens_total(=totals.prompt)。
- 其余族:并发/队列(requests_running/waiting、request_slots、preempted、preemption_seconds_total、kv_refused_total{reason=admit|grow}、kv_cache_used/capacity_tokens、*_peak 每秒+每抓取采样 :128-138)、草稿(draft_tokens_total、draft_tokens_accepted_total、draft_position_offered/accepted_total{position} 1-based 源=console.prom_totals accept_pos)、延迟直方图(time_to_first_token_seconds、request_duration_seconds、time_per_output_token_seconds、request_queue_time_seconds)、引擎(model_state 六态 one-hot、decode/prefill_tokens_per_second、max_context_tokens、**prompt_seconds_total=totals.prompt_ms/1000、decode_seconds_total=totals.decode_ms/1000**、experts_spilled(_bytes)、ram_experts_bytes、expert_lookups_total{tier=vram|peer|ram|ssd})、会话缓存(conversation_cache_* 族)、解码间隙(XGAP:decode_gaps_over_bar_total{cause}、decode_gap_last_ms{slot}、decode_gap_max_ms、engine_decode_busy_seconds_total、engine_decode_tokens_total)、硬件(gpu_memory_used/total_bytes、gpu_memory_part_bytes{part=experts|kv|other}、gpu_utilization_ratio 0-1、temperature、power、ram_used/total_bytes、ram_part_bytes)、路由(queue_refused_total{reason=full|timeout} server 级)。

### 9.7 版本字段
- /props(鉴权,handler_pages.py:51-56):build_info:"basalt <version>"、basalt:{version, capabilities:["answer_now","logprobs","documents"(,"video")]};version 源=engine.info.version。
- /v1/status:engine=version 字符串(service_status.py:374)。/metrics engine 节:lapilli="0.17.0"(固定)+info(引擎自报 version,可能 None)。/openapi.json 内嵌 version(handler.py:685-688)。/api/extra/version 固定兼容串勿用;/health 无版本。
- **优先级:/props basalt.version(最明确)→ 兜底 /metrics engine.lapilli + engine.version。**

### 9.8 本地源码限制
- 本地无 C++ 源码(无 .hpp/.cpp);bin/ 仅预编译 exe(basalt.exe 等)。engine INFO 行完整键集、XSLOT/XMAP/XGAP 的 C++ 生成端(console_stats.hpp)需上游 github.com/chris83-dev/lapilli-v100。
