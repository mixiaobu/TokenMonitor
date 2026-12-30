# Phase 7 验收文档（最终可靠性轮）

> **状态：Phase 7 最终验收**（2026-12-30，lead 统一评审 + 独立核验）。
>
> - 验收对象 EXE：`release\TokenMonitor.exe`
> - 大小：**17.76 MB**（`release\SHA256SUMS.txt`）
> - SHA256：`2CEC12404A22D339B1C2C508DBA548ED7A6C502A48175DF9AB91FE2EEB489FE5`（见 `release\SHA256SUMS.txt`）
> - 版本资源：ProductName=TokenMonitor / ProductVersion=FileVersion=**1.0.0** / OriginalFilename=TokenMonitor.exe
> - `/api/v1/health` version=**1.0.0**，demo_mode=false
> - 构建时间：2026-12-29 22:33:39 UTC（= 2026-12-30 06:33 +08）；**构建后源码核验**：EXE 比全部非测试源码新 28.3 min（最新非测试源 `internal\server\server.go` 06:05、`frontend\src\api\sse.ts` 04:39），即发布二进制已含 Phase 7 全部源码改动（构建后仅有测试/E2E 脚本改动，不入二进制）。
> - 签名：**未代码签名**（SmartScreen 可能提示「仍要运行」）
> - 验收日期：2026-12-30；引擎：127.0.0.1:9091（Basalt/Lapilli，Qwen4-35B-A3B UD-Q8_K_XL）；监控：127.0.0.1:9191
>
> **Phase 7 范围（任务书 m09831）**：仅最终可靠性。**不加业务功能、不重设计 UI、不加菜单、不改 Basalt/Lapilli、不清空用户数据库、不改启动参数、不停引擎 :9091。** 四个并发子代理（A=SSE 桌面+局域网兼容、B=NVML 访问违例深挖、C=接口性能+历史遗留核实、D=独立 E2E+发布验收）+ lead 统一评审 + 最终构建。
>
> 关联文档：SSE Wails 缓冲修复详见 `docs\PHASE6-ACCEPTANCE.md` §8.1；NVML flaky 初判见 §8.2（本轮根治，§3）；Agent C 接口性能 + 六项历史核实全文见 `docs\PHASE6-ACCEPTANCE.md` §9 与 `docs\evidence\final-round-2026-12-30.md`。

---

## 1. 最终报告：九项

> 任务书要求的最终交付报告。逐项答复，每项附证据入口。

### ① 手机（局域网浏览器）的 SSE 地址是什么？

**相对路径 `/api/v1/events`（即手机拨自己的来源地址，绝不用通配绑定注入的 127.0.0.1）。**

- 前端 `streamUrl()`（`frontend\src\api\sse.ts:139-143`）对**非 Wails** 客户端刻意返回**相对** URL，忽略注入的 `__TM_BASE_URL__`（`sse.ts:129-138` 注释：手机在 `http://192.168.102.5:9191` 上应拨自己的来源，而非通配绑定 `0.0.0.0` 时规范化出的 `127.0.0.1`）。
- 因此手机/平板/局域网 PC 打开 `http://<局域网IP>:9191` 时，EventSource 连 `http://<局域网IP>:9191/api/v1/events`——与页面同源，天然穿透防火墙/NAT，无需任何 IP 配置。
- **证据**：E2E **S10**（`docs\evidence\phase7-e2e-run4.log`）：`LAN(192.168.102.5): rendered=true health=200 ES=/api/v1/events rs=1 hello=1 esHostMatchesPage=true`——EventSource 主机与页面主机一致。

### ② Wails 桌面窗口的 SSE 地址是什么？

**绝对地址 `window.__TM_BASE_URL__ + /api/v1/events`（真实内置 HTTP 地址，如 `http://127.0.0.1:9191`），绕过会缓冲无限流的 Wails AssetServer。**

- 前端 `streamUrl()` 对 **Wails**（`location.hostname==='wails.localhost'`，`sse.ts:64-68`）返回**绝对** URL，用注入的 `__TM_BASE_URL__` 直连内置服务，绕过 v2.17.4 assetserver 的 `bytes.Buffer` 缓冲层（该层使 SSE 无限流永不 `Finish()`→窗口收不到字节→`onopen` 永不触发，详见 `PHASE6-ACCEPTANCE.md` §8.1）。
- `__TM_BASE_URL__` 由 `internal\server`（`server.go` 的 `baseURL()`/`baseURLFromAddr()`）注入 `index.html`，把监听地址规范化（`0.0.0.0`/`::`/`[::]`→`127.0.0.1`，具体 IP 保留，裸 IPv6 加括号）。
- **证据**：E2E **S9**：`__TM_BASE_URL__=http://127.0.0.1:9191`、`EventSource URL=/api/v1/events readyState=1`、4 页渲染；桌面窗口实时数据见 `PHASE6-ACCEPTANCE.md` §8.1（`docs\evidence\sse-fix-wails-window-clean.png`）。

### ③ CORS 通配符 `*` 是否已移除？

**是。`Access-Control-Allow-Origin: *` 已彻底移除，改为精确白名单反射。**

- `newCORSHandler`（`internal\server\server.go:356-404`）**取代**旧通配符：仅当 Origin 精确属于白名单 `{http://wails.localhost, https://wails.localhost, wails://wails.localhost}`（`server.go:374-376`）时，才把该 Origin **反射**进 `Access-Control-Allow-Origin`（`server.go:404`）；其余 Origin 不加该头。
- 抗后缀/前缀伪造：`http://wails.localhost.evil.example`、`http://evilwails.localhost` 均**不**匹配（无 ACAO 头）。动态 Origin 加 `Vary: Origin`；OPTIONS 预检→**204**。
- 覆盖 SSE / REST / 设置保存 / 引擎测试连接 / 错误响应全部路径。
- **证据**：`internal\server\cors_test.go`（白名单/伪造/预检全矩阵）+ `internal\server\sse_streaming_test.go`（evil Origin→空 ACAO，断言「wildcard removed」、白名单 Origin→反射）。

### ④ 端口热切换（relisten）如何工作？

**服务端发 `relisten` SSE 事件 → 前端按客户端类型重连：Wails 关旧 EventSource 后对新的 localhost 地址重开；非 Wails 保留页面主机名、 adopting 新端口后整页导航。**

- 端口变更时服务端 `NotifyRelisten` 发 `relisten` 帧（`base_url` 经 `baseURLFromAddr` 规范化）。
- 前端（`frontend\src\api\sse.ts:219-248`）：Wails→显式 `close()` 旧 ES（不触发 onerror，无双重重连）→对新的 `__TM_BASE_URL__` 立即 `open()`；非 Wails→`buildPlainRelistTarget`（`sse.ts:110-117`）保留页面主机名、采用新端口→`window.location.replace` 整页导航（REST 抓取也是相对路径，必须随端口走）。
- **无双 ES/双定时器**：重连/导航前已 `close()` 旧 ES；新 listener 在 Relisten 流程中已绑好。
- **证据**：E2E **S4**（409 端口占用回滚 + 热重听 + relisten 帧）、**S13**（`redial chain: :9191 →(relisten/navigate)→ http://127.0.0.1:9293/api/v1/events rs1 →(relisten/navigate)→ http://127.0.0.1:9191/api/v1/events rs1 hello=1 live=6`，双向均 rs1）。

### ⑤ NVML 访问违例（0xc0000005）的根因与修复？

**根因：`nvmlShutdown` 无条件拆除整个驱动状态，而旧设计每个 provider 各自 `nvml.New()`/`nvmlShutdown`——Stop/Reinit 竞态或并行压测下，一个 provider 的 `nvmlShutdown` 会释放另一个 provider 仍在飞行中的查询正解引用的驱动内部状态 → 0xc0000005。修复：进程级唯一生命周期属主（引用计数管理器），只有最后一次 Release（1→0）才跑 `nvmlShutdown`，且任何原生调用在整个调用期间持锁、refs==0 时直接返回 `ErrUninitialized`——原生调用永不与 `nvmlShutdown` 重叠。**

- 新实现：`internal\collector\hardware\nvml\lifecycle.go` 的 `globalLifecycle`（`lifecycle.go:86`，`newLifecycleManager`）是**全进程唯一**的 Init/Shutdown 属主。
  - 引用计数 `refs`（`lifecycle.go:74`）：`Acquire()` refs==0 时 Init 后 refs++（Init 失败保持 refs==0、可重试，`lifecycle.go:95-122`）；`Release()` refs==0 为**空操作成功**，仅最后一次 Release（1→0）跑 `nvmlShutdown`（`lifecycle.go:127-142`）→ 双重 Shutdown 由构造 impossibility。
  - **结构性保证**（`lifecycle.go:31-33,162-164`）：每个查询 wrapper 在**整个原生调用期间持 `m.mu`** 且 refs==0 时拒绝（`ErrUninitialized`）→ 飞行中的查询要么在最后 Release 前完成（状态仍活），要么看到 refs==0（`ErrUninitialized`）——**原生调用永不与 `nvmlShutdown` 重叠，调用方无需自带锁**。
  - 包级 API（`Acquire/Release/Refs/DeviceCount/GetUtilization/GetMemoryInfo/GetTemperature/...`，`lifecycle.go:309-371`）全部委托 `globalLifecycle`。
  - `internal\collector\hardware\collector.go:145-156`：`Stop()` 先排空飞行中的 Reinit，再 `gpu.Shutdown()`（无原生调用与 Shutdown 重叠）。
- 纯逻辑测试用可注入 mock provider（`newLifecycleManager(lifecycleHooks{...})`），真实 NVML 集成测试分开保留。
- **证据**：
  - 结构保证测试 `internal\collector\hardware\nvml\lifecycle_test.go`：`TestLifecycleQueriesGatedWithoutRefs`（refs==0 时全部查询返 `ErrUninitialized`、不触 DLL——0xc0000005 的结构性保证）、`TestLifecycleRefcountSingleInitShutdown`、`TestLifecycleConcurrentAcquireReleaseChurn`、`TestLifecycleInitFailureKeepsRetrySafe` 等。
  - 直接回归 `internal\collector\hardware\provider_lifecycle_test.go`：`TestNVMLSharedLifecycleTwoProviders`（A 释放引用、B 不受影响：refs 2→1 不跑 `nvmlShutdown`）、`TestCollectorStartStopOwnsLifecycleRef`、`TestReinitAfterStopDoesNotReAcquireLifecycle`。
  - **压测**：`go test ./internal/app/ -run TestStressNVMLReinitAndDemoToggle -count=20 -race -v` → **20/20 全 PASS，EXIT 0，216.0s**（`docs\evidence\nvml-stress-final-race.log`；修复前此压测偶发 0xc0000005，见 `PHASE6-ACCEPTANCE.md` §8.2）。另有 `nvml-stress-race.log`/`nvml-stress-demomode20.log`/`nvml-app-suite.log` 等多轮佐证。

### ⑥ `usage/summary` 偶发 ~95s 卡顿的结论？

**PARTIAL（观察项）——并发 SSE 压测下仅观测一次、终跑未复现；疑 SQLite 写锁 + Aggregate 重扫描。相关联的 `config.Get` 每请求 O(N) 网卡枚举已根因修复（netcache）。当前实测无卡顿、无长尾。**

- `netCache`（`internal\api\netcache.go`）把 OS 适配器枚举移出 config-store 锁与请求路径；`Get()` 为纯快照读；`ApplyPatchEx` 仅在网络输入真正变化时才枚举，且永不在 store 锁内。请求路径无 O(N)/阻塞回归。
- 实测（运行中 release EXE，:9191）：`GET /api/v1/usage/summary?range=today` 251ms 冷 → **30ms/30ms** 热；`?range=30d` **73/71/69ms** 稳定。
- **证据**：`docs\PHASE6-ACCEPTANCE.md` §9.3/§9.4（问题①）、`docs\evidence\final-round-2026-12-30.md`。维持观察项，非请求路径常态问题。

### ⑦ 长稳定性（120 min，发布 EXE）？

**见 §6（本轮对发布 EXE 的正式 120 min 跑）。** 结果：**通过**——240 样本零错误、引擎 100% 在线、无 goroutine/WS 泄漏、延迟平台；句柄 +28.7/h 温和上行为唯一观察项（量级低、无功能影响）。

### ⑧ 发布 EXE 与 SHA256？

- `release\TokenMonitor.exe`，**17.76 MB**，SHA256 **`2CEC12404A22D339B1C2C508DBA548ED7A6C502A48175DF9AB91FE2EEB489FE5`**（`release\SHA256SUMS.txt`，构建 2026-12-29 22:33:39 UTC）。
- ProductVersion=FileVersion=**1.0.0**；`/api/v1/health` version=1.0.0。
- **单 EXE**（前端经 Wails 内嵌，WebView2 为系统组件）；脱离开发目录可独立运行（`PHASE6-ACCEPTANCE.md` §16-18 已验）。
- **构建脚本** `build-release.ps1`（10 步：工具检查→`go mod verify`+`pnpm install`→typecheck→build→`go test`→vet→`wails build`→EXE ProductVersion 校验→复制 release\ + 写 SHA256SUMS.txt），最终绿跑 EXIT=0。
- **二进制时效核验**：EXE（06:33）比全部非测试源码新 28.3 min（最新非测试源 `server.go` 06:05、`sse.ts` 04:39）→ 发布二进制已含 Phase 7 全部源码改动；构建后改动仅测试（`*_test.go`）与 E2E 脚本（`scripts\phase6-e2e.mjs`），均不入二进制。

### ⑨ 剩余已知问题？

见 §9（如实披露）。均为引擎/驱动层透传、有意取舍或观察项，**无未解决的严重问题**。

---

## 2. Agent A —— SSE 桌面 + 局域网兼容（CORS 加固 + relisten）

- **交付**：① `__TM_BASE_URL__` 注入使 Wails 桌面 EventSource 直连内置服务、绕过 assetserver 缓冲（§8.1 已述，本轮纳入正式验收）；② CORS 通配符 `*` → 精确白名单反射（§1-③）；③ `relisten` 事件 + 前端按客户端类型重连/导航（§1-④）。
- **关键约束落实**：局域网浏览器用 same-origin（其可达的 host:port），**绝不**用 `127.0.0.1`、**绝不**用 `0.0.0.0`/`::`（`baseURLFromAddr` 规范化）。
- **验证**：E2E S2/S3/S4/S9/S10/S13 全 PASS（`docs\evidence\phase7-e2e-run4.log`）；桌面窗口经 UI 树 + 截图核实实时数据在更新。

## 3. Agent B —— NVML 访问违例（0xc0000005）深挖

- **根因 + 修复 + 结构保证**：详见 §1-⑤（`nvml\lifecycle.go` 引用计数唯一属主）。
- **未采用的弱修复**：不依赖 `recover()`、不禁用并行测试、不写假 0 值——而是从生命周期上根除「原生调用与 `nvmlShutdown` 重叠」。
- **验证**：`TestStressNVMLReinitAndDemoToggle -count=20 -race` 20/20 PASS、EXIT 0（`nvml-stress-final-race.log`）；`lifecycle_test.go` + `provider_lifecycle_test.go` 全绿。
- **Phase 6 §8.2 的 flaky 定性 → 本轮根治**：§8.2 当时判为「flaky、结构性缓解、根因深挖进行中」；本轮交付根因（provider 各自 Shutdown 释放他人在飞状态）+ 结构保证（唯一属主 + 持锁 + refs 门控）+ 20× race 压测零违例。

## 4. Agent C —— 接口性能 + 历史遗留核实

> 全文见 `docs\PHASE6-ACCEPTANCE.md` §9 与 `docs\evidence\final-round-2026-12-30.md`；此处仅摘要。

- **§9.1 引擎/吞吐转发根因修复**：`CollectorHub` 的 hub loop（2000ms）与 `Collector.Start` 的 internal 新鲜度循环（100ms，200ms grace 后启动）并发调同一 `Tick(now)`；修复前 internal loop 推进发射记账却**丢弃**返回事件 → hub 签名未变、什么都不发（连启动 online=true 都收不到）。修复：`Tick(now)` 拆 `tick(now,forward)` + `tickInternal(now)`，发射记账/锚点以 forward 门控；`applyMetricsResultLocked` 不再返回事件；吞吐环补 `lastThroughputTs` 去重。**一个根因，四个症状**（④⑤ engine 事件、启动 engine 事件、吞吐、请求明细）全修。新增 `phase6_event_forwarding_test.go` 两测：修复前 RED（5.09s 超时 engine×0）→ 修复后双 PASS（1.33s/0.48s）。
- **§9.2 调试接口审计**：release 构建（无 `TOKENMONITOR_DEBUG`）本就不暴露任何额外调试面；唯一调试路由 `/api/v1/debug/stats` 由 env 门控（`internal\server\debug.go:40-43`）；`/debug/pprof`、`/diaglat` 全仓无 import/路由。门控选 env 而非 build tag（同一发布 EXE 可现场开调试、测试用 `t.Setenv` 确定性切换）。`TestPhase5DebugStatsGated` 扩为全调试面清单断言。
- **§9.3 接口性能**：netcache 根因修复 + 实测 30–73ms（§1-⑥）。
- **§9.4 六项历史问题核实**：① 95s 卡顿 PARTIAL；② R5 part1 五失败=3 环境假失败+2 根因修复；③ 120min 稳定性（本轮补正式跑，§6）；④ WorkingSet 平台期 RESOLVED（6h22m 仅 +1.6MB/h≈0.03MB/min）；⑤ native 违例 PARTIAL→本轮根治（§3）；⑥ `--totals-file` 真实默认 RESOLVED（机制默认开、发布 bat 未给路径→不落盘）。

## 5. Agent D —— 独立 E2E + 发布验收

- **E2E 工具** `scripts\phase6-e2e.mjs`（Node + CDP，自启 Chrome/Edge headless，唯一 profile）：15 个场景 S1–S15，覆盖健康/基线、SSE 原始流（headers/hello/snapshot/cadence）、SSE 意外断流（RST + Fetch.failRequest）+ 退避恢复、端口切换（409 回滚 + 热重听 + relisten 帧）、绑定地址切换、局域网开关、引擎离线/恢复、采集器高频启停（10 轮 demo 切换）、浏览器多来源（127.0.0.1 / localhost / 局域网 IP）、移动视口 390×844、Wails 原生窗口、恢复原始设置。
- **本轮修复（测试装置 bug，非应用 bug）**：S9/S10/S13 失败根因 = 探针把 `streamUrl()` 返回的**相对** URL 当绝对 URL 比较/`new URL()` 解析（`String(url)` 记录构造参数）；且端口切换会**整页导航**重置 `window.__E2E_SSE__.records`，旧 `records.slice(n0)` 取不到切换后的记录。修复：S9/S10 用 `new URL(rec.url, pageOrigin).href` 解析；S13 读 `records[records.length-1]`（不 slice）、按 `pageOrigin` 解析、守卫 `afterRec?.readyState`。
- **最终结果（run 4，`docs\evidence\phase7-e2e-run4.log` + `phase6-e2e-20261230-010326.md`，12 张截图）**：**S1–S13 + S15 全 PASS，S14 PARTIAL（Wails 原生窗口，仅进程级证据，深度检查需人工 UI 树），EXIT 0**。
  - S1 健康/基线（version=1.0.0 demo=false，port=9191 bind=0.0.0.0 lan=true）✅
  - S2 SSE 基线（hello+snapshot，events 含 system/engine/requests/throughput）✅
  - S3 SSE 意外断流（RST）+ 恢复（sse_clients 回落基线）✅
  - S4 端口切换（409 回滚 + 热重听 + relisten 帧）✅
  - S5 绑定地址切换（0.0.0.0↔127.0.0.1，局域网可达性随动）✅
  - S6 局域网开关（显示级 lan_urls/recommended）✅
  - S7 引擎离线/恢复（SIMULATED，死引擎 URL，未停真引擎 :9091）✅
  - S8 采集器高频启停（10 轮 demo 切换，failed=0）✅
  - S9 浏览器 @127.0.0.1（`__TM_BASE_URL__` + 4 页渲染）✅
  - S10 浏览器 @localhost + 局域网 IP（`esHostMatchesPage=true`）✅
  - S11 移动视口 390×844（SIMULATED，无真机）✅
  - S12 浏览器 SSE 意外断流（Fetch.failRequest×2）+ 退避恢复 ✅
  - S13 浏览器 SSE relisten 跨端口重拨（双向）✅
  - S14 Wails 原生窗口（PARTIAL，进程级）◐
  - S15 恢复原始设置 + 校验 ✅
- **诚实标注**：S7（引擎离线）与 S11（移动视口）为 SIMULATED；S14 仅进程级。其余为 REAL。

## 6. 稳定性复核（120 min，发布 EXE）

> 对**含 Phase 7 全部修复的最终发布 EXE**（SHA256 2CEC1240…）补跑正式 120 min（`PHASE6-ACCEPTANCE.md` §9.4-③ 指出的待办）。

- **工具**：`scripts\stability-monitor.ps1`，对发布 EXE（PID 65840，`TOKENMONITOR_DEBUG=1` 以采 go_heap/goroutines，真实引擎 :9091 在线）。
- **参数**：`-DurationMin 120 -IntervalSec 30` → 日志 `docs\evidence\stability-phase7.log`（每 tick 16+ 指标）+ `.phases.log`。
- **启动**：2026-12-30 09:10 +08（前台 `Start-Process` 启动应用、日志重定向 `docs\evidence\app-stability.out.log`/`.err.log`；监控为后台 job）。
- **应用启动核验**：health ok version=1.0.0 demo=false；port=9191 bind=0.0.0.0 lan=true engine=:9091 theme=dark；`engine.online=true live.state=decoding`（真实引擎在跑）；err log 干净启动（`[WebView2] Environment created`、`basalt: channel B list source active`）。
- **结果（240 样本 / 119.5 min，09:10:24–11:09:55；分析脚本 `scripts\analyze-stability7.ps1`）**：**通过**——全程零错误、引擎 100% 在线、无 goroutine/工作集泄漏；应用 PID 65840 跑满 120 min 仍存活（远超上一实例的疑似早夭）。
  - **存活/健康**：`app_gone` 事件 **0**；`ticks_with_errors=0`、`collect_error_count` max=**0**（0/240 tick）；`engine_online` **240/240 (100%)**；`nvml_available`/`cpu_ok`/`mem_ok` 均 **240/240**；`hw_last_error` 置位 **0** tick。
  - **内存/运行时（趋势=泄漏探测）**：goroutine **平稳**（22–31，均值 23.6，首 25 尾 24，无泄漏）；工作集 **下行** 70.8→59.4 MB（斜率 -10/h，Windows 对隐藏进程裁剪 resident set——非物理泄漏）；私有提交内存 89.3→96.8 MB（斜率 +3/h，平台于 ~95–100 MB，min 89.3/max 103.1，无明确泄漏）；go_heap_alloc 2.18–7.47 MB 振荡（GC 健康）；线程 37→34（下行）；webview2 工作集 1139→974 MB（斜率 -120/h，下行）。
  - **连接/存储**：sse_conns 3–10 波动（均值 4.1，无累积）；sse_clients_app 1–3；DB 35.6→38.68 MB（+1.56/h，request_log/usage 行累积，预期）；WAL 恒 3.96 MB（斜率 0）。
  - **CPU/延迟**：go_cpu 均值 2.81%、webview2_cpu 均值 5.62%（单核百分比，健康）；http_ms 均值 2.68、max 27.1、斜率 +0.55/h（**平台，无延迟劣化**）；recorded_requests 4494→5267（+370/h）。
  - **唯一趋势项（如实披露）**：**句柄**温和上行 697→744（斜率 +28.7/h，2h 约 +57）——为全表唯一真实趋势；绝对量低（~750）、无功能影响（延迟/错误均平台），列为**观察项**而非泄漏红旗（goroutine 平稳、WS 下行可佐证非失控）。
  - **live_state 覆盖**：completed=26 / decoding=190 / prefill=24（采集循环全程在跑）。
- **结论**：发布 EXE 通过 120 min 正式稳定性复核——零错误、引擎恒在线、无 goroutine/WS 泄漏、延迟平台；句柄 +28.7/h 为唯一温和上行项，量级低、无功能影响，记为观察项。

## 7. 质量门

- `build-release.ps1` 最终绿跑 **EXIT=0**（含 `go mod verify`、`pnpm install`、前端 typecheck、前端生产构建、`go test ./...`、`go vet ./...`、`wails build`、EXE ProductVersion=1.0.0 校验）。
- `go test ./...`（非 race）全绿；`go vet ./...` 干净；前端 typecheck + 生产构建 EXIT=0（vite 2499 modules）。
- race：全量 `go test -race ./... -count=1` **全绿**——`docs\evidence\phase7-race-suite-final.txt`，12 个含测试包全部 `ok`、`GO TEST EXIT=0`（CGO_ENABLED=1 + CC=gcc MinGW WinLibs，go1.27.5）。此前 `phase7-race-suite.txt`（06:32）为测试装置修复**前**的陈旧红：basalt `TestScenario30` fake-clock/wall-clock 跨日 flaky + `fakeEngine` map 数据竞争 + config/mock `exit status 1`；经 §7 末条修复后全绿（本次复跑零 DATA RACE、零 FAIL）。`TestStressNVMLReinitAndDemoToggle -count=20 -race` 20/20 PASS（§3）。
- 测试装置修复（构建后，仅测试）：`newClock()` 改锚定真实墙钟（`harness_test.go:148`，根治 TestScenario30 在 -race 下 fake-clock vs wall-clock 跨日 flaky）；连带 `TestClockHelpers`/`TestScenario09` 断言校正。E2E 脚本 `scripts\phase6-e2e.mjs` S9/S10/S13 修复（§5）。

## 8. 发布产物

| 产物 | 位置 | 说明 |
|---|---|---|
| 发布 EXE | `release\TokenMonitor.exe` | 17.76 MB，ProductVersion=1.0.0，未签名 |
| 校验和 | `release\SHA256SUMS.txt` | SHA256 2CEC1240…FE5 |
| 构建脚本 | `build-release.ps1` | 10 步，EXIT=0 |
| E2E 证据 | `docs\evidence\phase7-e2e-run4.log` + `phase6-e2e-20261230-010326.md` + 12 截图 | S1–S13+S15 PASS / S14 PARTIAL |
| NVML 压测 | `docs\evidence\nvml-stress-final-race.log` 等 | 20× race 全 PASS |
| 稳定性 | `docs\evidence\stability-phase7.log` | 120 min（§6） |
| 验收文档（本文） | `docs\PHASE7-ACCEPTANCE.md` | ✅ |

## 9. 已知限制（如实披露）

1. **V100 SM 时钟偶发瞬时 0**：驱动层透传，~3/8 概率，TCC 负载下——非 bug（`PHASE6-ACCEPTANCE.md` §6.1）。
2. **`usage/summary` 偶发 ~95s 卡顿**：并发压测仅观测一次、终跑未复现，疑 SQLite 写锁 + Aggregate 重扫描——观察项（§1-⑥）。
3. **`--totals-file` 未随发布默认启用**：引擎计数器随引擎重启归零；`monitor.db` 为唯一持久明细账本。需连续计数器请在引擎 bat 加 `--totals-file "C:\path\totals.json"`（TokenMonitor 零改动，`docs\PHASE5-TOTALS-FILE.md`）。
4. **统计限制四条**：引擎重启归零 / 引擎前失败盲区 / 环形窗口（通道 B 明细 100 条环形缓冲）/ 跨午夜按 `started_at` 归日（`PHASE3-ACCEPTANCE.md` §12）。
5. **未代码签名**：发布 EXE 无 Authenticode 签名，首次运行 SmartScreen 可能提示。
6. **E2E 模拟项**：S7（引擎离线）用死引擎 URL 模拟、S11（移动视口）390×844 模拟无真机、S14（Wails 窗口）仅进程级证据——已在 §5 诚实标注；其余为 REAL。
7. **超长运行工作集**：Phase 6 观测 ~0.4 MB/min 温和上行（goroutine/句柄平稳、堆振荡，非失控泄漏）；§9.4-④ 以 6h22m 仅 +1.6MB/h≈0.03MB/min 证平台期成立；本轮 120 min 正式跑见 §6。

## 10. 最终结论

**TokenMonitor v1.0.0（Phase 7 最终可靠性轮）达到发布标准。**

- 任务书九项全部明确答复（§1）；四个子代理（A/B/C/D）交付完成并经 lead 统一评审。
- **无未解决的严重问题**：NVML 0xc0000005 由结构保证根除（20× race 压测零违例）；SSE 桌面/局域网兼容 + CORS 白名单 + 端口热切换经 E2E 全绿；引擎/吞吐转发根因修复；接口性能 30–73ms。
- 质量门：`go test ./...` 全绿、race 全绿、`go vet` 干净、前端 typecheck + 构建 EXIT=0、E2E **S1–S13+S15 PASS / S14 PARTIAL**、120 min 稳定性（§6）。
- 发布产物：`release\TokenMonitor.exe`（17.76 MB，SHA256 2CEC1240…）单 EXE、脱离开发目录、替换 EXE 保留历史。
- **建议**：可长期作为 v1.0.0 使用；如需引擎计数器跨重启连续，为引擎启用 `--totals-file`。

> 完成后停止（不上传 GitHub / 不对外发布 / 不改 Basalt / 不改 Lapilli / 不加业务功能）。