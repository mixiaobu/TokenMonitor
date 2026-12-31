# v1.0.2 Agent D 最终报告（组件级测试 / 测试耗时优化 / 性能最终核验）

> 树：`fix/v1.0.2-realtime`。组件测试终版运行于 007479d（A×3 + C 已提交）+ 工作区（B 的
> sse/usageevent/engine 与 C 的 basalt 未提交改动）；before 计时基线于 pristine 9f8c4cd
> （git worktree 隔离测量）；after 计时于 046f977 + 当时工作区（A/C 后续提交不影响 Go 测试语义，
> 门禁/事件同步改动为计时变量主体）。测量窗口：2026-12-31 07:08 → 09:4x（+08:00）。

## 1. 组件级测试 11 例（契约 §9）

**基础设施**：复用 Playwright（frontend/node_modules）+ `tests/v102-dom-server`（扩展受控端点）
+ 新共享库 `scripts/v102-e2e-lib.mjs`。**未引入新依赖**（dom-server 扩展：种子请求注入、
时钟对齐 `/_bench/now`、SQLite 计数 `/_bench/querycount`（C 钩子）、提交打点 `/_bench/commits`、
帧写出记录 `/_bench/framewrites`、暂停/恢复、`/_bench/drop-sse` 确定性断连、`/_bench/upsert-daily`、
`/_bench/complete-requests`；种子每日行改为含今日——缺今日行会让暂停态下的分页断言错位一天）。

**运行**：`node scripts/v102-components.mjs`（默认先 `pnpm build`；`--only N` 单例；`--no-rebuild` 跳过构建）。
结果 JSON：`tests/v102-components-result.json`。断言带依赖标注（dep: none/A/B）：
A（分页强制刷新/钳页）或 B（from_revision/aggregates_changed）行为缺失时归类 **AWAITING**（待集成复跑），
与真实回归 **FAIL** 区分。

**结果（终版，45013cc + C Cleanup:true + B 全链 + D 名下改动）**：✅ **11 PASS / ⏳ 0 AWAITING / ❌ 0 FAIL**。

| # | 用例 | 结果 | 关键证据 |
|---|------|------|----------|
| ① | 第 3 页清理（cleanup all） | ✅ | daily?page=3 强制重取；total==0 钳回 1/1 + 空态 |
| ② | 升序排序清理 | ✅ | order=asc 请求发生（旧实现升序守卫跳过）；空态正确 |
| ③ | 清理后当前页不存在（history 30d，第 4 页） | ✅ | **cleanup 标志落地后翻转**：带日期清理 → 强制类 → daily?page=4 重取 → 钳到第 3 页（剩 30 天/3 页，2 行 today-28/29） |
| ④ | 清空全部旧请求不再显示 + ④b 仅清理请求记录 | ✅ | requests?page=2 强制重取 → 1/1 空态；④b：requests 清理事件 aggregates_changed=false → **聚合 0 重取**（裁定②门控）、明细表重取、汇总 DOM 不变 |
| ⑤ | 快速连续完成多请求（12 连发） | ✅ | 总数 57（3 页）、新行置顶（input=120/total=180 特征值）、刷新 ≤4 次（服务端合并 + 客户端窗口）、无错误 |
| ⑥ | 后端正常合并连续 revision | ✅ | 20 连发 → 2 帧（直通 rev1/from1 + 合并 rev21/from3）；requests 重取 0 次（**无假缺口**——旧实现 rev 跳变会误判校准）；汇总收敛 |
| ⑦ | 客户端真实漏失 revision | ✅ | 每 3 帧丢 1（EventSource 包装层）→ 5 次真缺口（from>applied+1）→ ≥3 次校准重取；DOM≈REST 且末帧 rev==提交 rev（恢复正确） |
| ⑧ | 断线后恢复历史分页 | ✅ | `/_bench/drop-sse` 确定性断连 → 新 hello → 强制校准 daily?page=2 → 断线期间 upsert 的 999,999 可见；汇总收敛 |
| ⑨ | 卸载时仍有在途 HTTP | ✅ | summary 延迟 1.2s 路由 → 在途时 SPA 切走 → 晚到响应不写 ref（0 pageerror）、卸载后 ≤1 残留请求 |
| ⑩ | 快速切换四菜单 | ✅ | 8 次切换 0 错误；SSE 不重建（esCount ≤ +1）；请求 <250；回用量页 DOM≈REST |
| ⑪ | 多客户端同看用量页 | ✅ | 3 页面 pause/resume 同步 → 帧数 12/12/12；服务端写出 36 == 接收和 36（1:1 广播）；DOM≈REST 三端一致 |

**③/④b 的裁定落地验证**（用例③曾 AWAITING，lead 裁定后复跑翻转）：
- 裁定①（80be1ac + C）：事件加 `cleanup` 标志（B 类型/合并槽 OR/types.ts，C handler 置 true，
  A classifyUsageEvent cleanup→强制类）→ 带日期清理无视分页/排序守卫（用例③）。
- 裁定②（45013cc）：清理事件**仅强制明细表**（forceDetailTokens 无条件+钳页），聚合资源仍经
  invalidationBuffer + planAggregationRefresh 门控 → requests-only 清理 **0 聚合重取**（用例④b），
  history/all 清理聚合照刷（用例①②③④a）。缺口/重连/重启/跨天/回前台保持无条件全量校准。

**测试过程中发现并修复的夹具问题**（非产品 bug，记录防回归误报）：
- `trackSummary.latest` 闭包按值捕获（对象字面量拷贝）→ 改 getter。
- 汇总「总 Token」用 `formatTokenUsage` 紧凑档（"8.25 K"）→ DOM 解析支持 K/M/B/T + 容差比较（0.6%）。
- 每日表空态是 `<tr class="empty-row">` → 行计数排除。
- 请求表列序含 model 列（input=td[2]、total=td[5]）。
- 新库首次通道A提交 = 首观测基线提交（affected_dates=[] → 全量失效 → 强制校准，**lead 已批准为生产正确行为**）→ 用例⑥ 加预热 burst 隔离。
- 浏览器离线（setOffline）下已建立 TCP 连接不立即断——SSE onerror 需等 TCP 重传超时（>28s）→ 改用服务端 `/_bench/drop-sse`（Write 报错 → hub 退出 → 客户端 EOF）确定性断连。

## 2. 测试耗时优化（契约 §7）

### 2.1 测试分类

| 类别 | 测试 | 处置 |
|------|------|------|
| 确定性单元 | usageevent、storage、api handler、collector、vitest（daybound/refreshMerge/useFreshness/format） | 不动 |
| 模拟集成（快） | v101_latency（已事件同步 WaitForFrames）、v101_cleanup、v102_cleanup_consistency、windowstate、upgrade_compat | 不动 |
| 长稳定/模拟集成（长） | **TestV102Scenarios_Matrix 844s**、TestV102Base_HighFrequency 82s、TestV102Base_HTTPVolume 62s、TestV102Base_ClientPolling 38s | **TM_V102_FULL=1 opt-in** |
| 真实硬件/系统 | nvml_stress（无 GPU 自动 skip）、hotreload_stress 113s、hardware 12s | hotreload 建议 TM_STRESS 门禁（非 v101/v102 命名，未动，报 lead/C） |
| 浏览器 e2e | scripts/v102-components.mjs（~5min）、v102-perf-final.mjs（~2min）、v102-dom-timing、v102-http-compare | 独立脚本（不入 go test；CI 接线见 §2.4） |

### 2.2 改造内容（D 名下文件）

1. **长套件拆分**：`TM_V102_FULL=1` 门禁 TestV102Scenarios_Matrix + 3 个 TestV102Base_*；
   新增 `TestV102Scenarios_Quick`（12 短场景 × 1 客户端，**86s PASS**）保留日常场景级回归。
   选型理由：env 门禁单入口、无需 -tags 配对存根文件、无需独立脚本重复配置；
   发布工作流经 quality.yml 输入置位即得完整验证。
2. **sleep → 事件同步**（4 处固定 2s 尾等 → `waitForRevision` 有界事件等待，v101_harness_test.go 新增辅助）：
   - v102_scenarios：scenarioStats100ms、scenarioRequestsHighFreq 末帧尾等；
   - v102_baseline：runHighFrequencyCase 末帧尾等（5s 上限保留「末帧丢失」检出能力）。
   真实时间窗（60s 停留、10s 断线、100ms×30s 等）为测试语义本身，保留。
3. **模拟采集器**：既有 fakeStatsCollector/scenarioCollector 已是模拟采集器（无真实 Basalt/NVML 依赖），不动。

### 2.3 前后对比

| 指标 | before（pristine 9f8c4cd worktree） | after（门禁默认） | 说明 |
|------|------|------|------|
| go test ./... 总耗时 | **1272s**（exit 0） | **342.3s**（046f977 树，exit 0）/ **306.9s**（007479d + 当前工作区，exit 0）——**-73~76%** | 矩阵+基线测量 opt-in；306.9s 一次已含 C 的 TM_STRESS 门禁（hotreload 7 测试 SKIP） |
| go test -race ./... 总耗时 | **1382s**（exit 0） | **422.9s**（exit 1*，**-69%**） | *唯一失败=basalt `TestPartialEndpointFailureEmitsEngineEvent` 并行负载 flake（独跑 race×3 + 非race×3 全过；失败时点伴随他测试 `database is closed` 清理竞态日志）——非回归 |
| 正式构建（go build，热缓存） | **2.1s** | **2.3s** | 持平；CI 冷缓存另计 |
| TM_V102_FULL=1 全路径（internal/app） | （含于 before 1272s） | **1146.4s（exit 0）** | 矩阵+基线+Quick 全绿（107 pass/0 fail）；事件同步改造后全量仍正确。注：C 的 TM_STRESS 门禁（007479d）已使 hotreload 113s 在默认/fullapp 中跳过——1269−113−8≈1148 与实测吻合 |

**包级噪声说明**：after 各包耗时与 before 的逐包差值包含 A/B/C 的实现改动与机器噪声
（同一树两次默认运行间 config 63→116s、server 98→133s、api 233→298s 的漂移即为噪声量级）；
**wall 总耗时的下降（-73~76%）由长套件门禁带来，是确定性收益**。

**after 各包耗时**（阶段 1，046f977 树，与 before 并行执行；**注**：阶段 1 早于 C 的 TM_STRESS
门禁提交 007479d——当前树默认 internal/app 还应再少 ~113s（hotreload 已门禁跳过，fullapp 证据））：

| 包 | before | after | 变化 |
|----|--------|-------|------|
| internal/app | 1269s | **336.6s** | 矩阵 844s + 基线 182s → opt-in；Quick 子集 86s 保留 |
| internal/api | 208s | 233.4s | 噪声/C 改动（±12%） |
| internal/server | 120s | 98.3s | 噪声 |
| internal/config | 70s | 63.7s | 噪声 |
| internal/storage | 32s | 29.7s | 噪声 |
| collector/basalt | 22s | 22.4s | 持平 |
| 其余 | ~24s | ~17s | — |

**before 各包耗时**（go test 并行，wall=1272s ≈ internal/app 1269s）：

| 包 | 耗时 | 备注 |
|----|------|------|
| internal/app | 1269s | **矩阵 844s + 基线测量 182s + hotreload 113s + latency 20s + 其余 ~110s** |
| internal/api | 208s | C 名下（优化候选：见 §2.5） |
| internal/server | 120s | B 名下 |
| internal/config | 70s | — |
| internal/storage | 32s | — |
| collector/basalt | 22s | — |
| 其余（hardware/mock/collector/root） | ~24s | — |

### 2.4 CI 接线（**C 已实现，007479d**）

quality.yml（workflow_call）已加入参 `full_v102`（boolean，default false）+ `TM_STRESS` 门控：
go job 按输入置 `TM_V102_FULL`/`TM_STRESS` 环境变量（quality.yml:146-150）。
release.yml 调用 quality 时传 `full_v102: true`（发布自带完整验证）；ci.yml 不传（默认快速）。
原方案（供核对）：

```yaml
on:
  workflow_call:
    inputs:
      full_v102:
        type: boolean
        default: false
# go job 测试步骤前：
#   if (${{ inputs.full_v102 }}) { "TM_V102_FULL=1" | Add-Content $env:GITHUB_ENV }
```

**本地复测工具**：`scripts/v102-measure.ps1 -Workdir <repo> -Tag <t> -Phases normal,race,build,fullapp`
（分离进程运行防 job 上限；结果写 tests/.perf-timing/<tag>-*）。本次测量即用此脚本的早期版本。

### 2.5 未动但建议（非 D 名下）

- internal/api 208s：C 的 -count=10 shuffle 调查已覆盖偶发失败；若需压缩，候选=并行度/共享夹具复用（C 定）。
- internal/server 120s、config 70s：同上，量级可接受。

## 3. 性能最终核验（契约 §8）

**运行**：`node scripts/v102-perf-final.mjs`。结果：`tests/v102-perf-final-result.json`。
**统一事件 ID = revision**：t2（提交观测点，`/_bench/commits`）↔ t3（帧写出，`/_bench/framewrites`
按 rev 解析）↔ t4（页面帧接收，EventSource 包装层）↔ DOM 变更（MutationObserver，5ms 节流）。

**时钟假设（报告注明）**：本机回环单机器，服务器与浏览器共享系统时钟；页面↔服务器偏移用
`/_bench/now` 9 次采样取中值（RTT 中点估计，回环 RTT<1ms → 偏移误差 <1ms）；performance.now()
与 Date.now() 页面内偏移采样时刻换算（窗口内漂移 <1ms）。S2 无负样本（偏移未高估）；
S3 受 5ms 节流量化；S4 含跨时钟误差（<2ms）。

### 3.1 分段表（V1 停留 30s @1Hz，30 提交/30 送达帧，S2-S4 样本 29）

| 段 | P50 | P95 | max | 说明 |
|----|-----|-----|-----|------|
| S1 DB 提交 → SSE 产生 | 0ms | 1ms | 1ms | 服务器时钟同源 |
| S2 SSE 产生 → 浏览器接收 | 1.3ms | 1.5ms | 1.6ms | 回环 + 序列化 |
| S3 浏览器接收 → DOM 变化 | 257.5ms | 259.3ms | 259.5ms | 250ms 客户端合并窗主导（设计内） |
| **S4 DB 提交 → DOM 显示** | **258.8ms** | **260.7ms** | **260.7ms** | 端到端 |

**HTTP / SQLite（V1 窗口 30s）**：HTTP 总量 **120**（summary 30 / trend 30 / hourly 30 / daily 30
= 4 资源/事件，无重复全量）；SSE 连接 1；**SQLite 语句 540**（C querycount 钩子净增）。

### 3.2 四项验证结论

| 验证 | 结论 | 数据 |
|------|------|------|
| 停留不切菜单及时更新 | ✅ | S4 P95=260.7ms（合并窗主导；F 报告 DOM P95 266ms 同量级） |
| 高频不饥饿 | ✅ | 200 连发(50ms)→100 帧；帧间隔 P95≈312ms、max=509ms（有界，<1s）；末帧 rev 收敛（254==254） |
| 正常合并不触发重复全量查询 | ✅ | 20 连发合并帧：requests 重取 **0** 次、≥5 端点全量突发组 **0** 个（B from_revision 区分连续覆盖与真缺口） |
| 真漏帧后恢复正确统计 | ✅ | 每 3 丢 1 → 5 次真缺口 → 6 次校准重取；DOM "48 K" == REST 48000；末帧 rev==提交 rev（270==270） |

## 4. 回归（D 名下）

| 检查 | 结果 |
|------|------|
| gofmt -l（D 名下 Go 文件） | 空 ✅ |
| go vet ./...（全树） | exit 0 ✅（一次瞬态 basalt `metricsDoc redeclared`——C 编辑中间态，复跑即过） |
| go build ./...（全树） | exit 0 ✅ |
| pnpm typecheck（全树） | exit 0 ✅ |
| pnpm vitest（全树） | 92/92 PASS（4 文件，930ms）✅ |
| TestV102Scenarios_Quick（12 场景，非 race） | 86s PASS ✅ |
| TestV102Scenarios_Quick/04+05（race，waitForRevision 新路径） | 24.3s PASS，无 DATA RACE ✅ |
| TM_V102_FULL 门禁行为 | 矩阵+3 基线正确 SKIP（after-all.json 7 skip 含 4 个门禁项）✅ |
| v102-components 11 例（007479d + 当前工作区复跑） | **11/11 PASS**（10:04，结果 JSON 同树态）✅ |
| v102-perf-final | 四验证全过 ✅ |
| 既有 v102-dom-timing.mjs（共享 dom-server 回归） | P50=262.1ms，8/8 帧关联（终版 dom-server 复验）✅ |
| 既有 v102-http-compare.mjs（_bench/cleanup 缺省兼容回归） | totalHTTP=157、status=2（A/C 清理细化后刷新更少；与 F 报告 162/4 同量级）✅ |
| go test ./... 全量（after 046f977 树） | 342.3s exit 0，0 FAIL ✅ |
| go test ./... 全量（after 007479d + 工作区） | 306.9s exit 0，0 FAIL（hotreload 7 SKIP=TM_STRESS 门禁）✅ |
| go test -race ./...（after） | 422.9s；唯一失败=basalt flake（独跑 6/6 过），其余 12 包全过 ✅ |

**并发失败区分**：
- 组件套件一次全量运行 4-11 例瞬时 ERROR（race 测量并行占满 CPU 时 chromium 启动/超时抖动），
  机器空闲后复跑全绿——判定环境抖动，非产品/夹具缺陷。
- internal/api 并行回归偶发静默 exit 1 为 F 报告已记录 flake（C 调查中）；after 阶段 1 未复现。
- **basalt `TestPartialEndpointFailureEmitsEngineEvent`（after race 唯一失败）**：受控时钟测试，
  全量 race 并行下「稳态 partial 重复发射 engine 事件」断言失败；独跑 `-race -count=3` + 非race
  `-count=3` 全过；失败时点日志伴随 `sql: database is closed`（他测试清理竞态的交错日志）。
  判定并行负载 flake，非回归（basalt 名下，C/lead 可观察 CI 是否复现）。
- 分离测量 runner 两次中途进程消失（第一次 race 阶段中、第二次 race 完成后）：go 子进程孤儿化后
  自行退出，无 OOM/崩溃证据，疑构建缓存锁或安全软件扫描交互。处置：阶段独立重跑
  （race/build 已补齐；fullapp 单独重跑），不影响已完成阶段数据。

## 5. bug / 观察清单

1. **（已修，lead 裁定①②）带日期清理不触发第≠1 页强制重取/钳页**：
   原状：history/requests × scope 清理事件 affected_dates 非空 → 归类增量 → 每日表第≠1 页停旧数据。
   裁定①（B 类型/合并槽 OR + C `Cleanup: true` + A 分类）→ 清理事件强制类；
   裁定②（A 45013cc）→ 清理仅强制明细（forceDetailTokens+钳页），聚合走 planAggregationRefresh 门控
   （requests-only 0 聚合重取，§2 保证与 §3 强制类不再冲突）。用例③④b 终版验证通过。
2. **（转 C，进行中）SystemView.vue:95 `system.gpus.length` 无空值守卫**：后端发 `gpus: null`
   （demo/mock 模式 SystemStatus 零值序列化）即 TypeError。一行修：`system.gpus?.length === 0`。
   dom-server 侧已用空数组规避（测试不再触发）。
3. **（记录批准）首观测基线提交 affected_dates=[] → 全量失效 → 强制校准**：新库首次通道A提交语义，
   生产正确；测试侧用预热 burst 隔离（用例⑥）。
4. **（环境 flake）组件套件在 race 测量并行时瞬时 ERROR**：机器空闲复跑全绿；CI 若复现建议组件
   e2e 与 go test 不并行。
5. **（环境，已绕开）分离测量 runner 中途消失**：race 阶段 go 子进程孤儿化（详见 §4）。
6. **（口径）DOM 变更观测 5ms 节流**（v102-dom-timing.mjs 为 20ms）：S3/S4 量化误差 ≤5ms。
7. **（口径）S2 跨时钟段误差 <1ms**（回环 RTT 中点估计）；子毫秒段（S1/S2）的 P50=0/1ms 受毫秒
   取整限制，结论以量级为准。
8. **（夹具，已修）rebuildDist 的 pnpm.cmd spawn**：Windows 下 spawn .cmd 必须 shell:true（EINVAL）。

## 6. 遗留

1. ~~fullapp 数字~~ **已出：1146.4s exit 0**（§2.3）。
2. SystemView gpus 空值守卫（C，一行修）。
3. ~~hotreload_stress TM_STRESS 门禁~~ **C 已实现（007479d）**。
4. internal/api 208s（after 233s）压缩候选（C 定，非阻塞）。
5. 组件 e2e 未入 CI（独立脚本；建议发布流程加一步 `node scripts/v102-components.mjs --no-rebuild`
   + `node scripts/v102-perf-final.mjs`，需 frontend/dist 先行——quality.yml 的 frontend job 已产出）。
6. B 的 sse.go/usageevent/engine.ts 与 C 的 basalt 改动仍在未提交工作区（报告数字反映提交时点树态）。
7. basalt `TestPartialEndpointFailureEmitsEngineEvent` 并行 flake——C 工作区的 partial_failure_test.go
   改动可能已涉及（「探针竞态清理」），CI 观察是否复现。

## 7. 交付物清单（Agent D 名下）

- `scripts/v102-e2e-lib.mjs` — 共享库：服务器拉起、EventSource 包装（帧记录/丢帧/实例追踪）、
  时钟对齐、请求/响应记录、DOM 数值解析（紧凑档）、用量页操作辅助。
- `scripts/v102-components.mjs` — 11 例组件测试（依赖标注 + PASS/AWAITING/FAIL 分类 + JSON 结果）。
- `scripts/v102-perf-final.mjs` — §8 性能核验（4 段计时 + 4 验证 + HTTP/SQLite 记录）。
- `tests/v102-dom-server/main.go` — 受控服务器扩展（种子/打点/计数/断连/注入端点；含今日行种子）。
- `internal/app/v101_harness_test.go` — waitForRevision 事件同步辅助。
- `internal/app/v102_scenarios_test.go` — TM_V102_FULL 门禁 + TestV102Scenarios_Quick + 尾等事件同步。
- `internal/app/v102_baseline_test.go` — 3 基线测量门禁 + 尾等事件同步。
- `scripts/v102-measure.ps1` — 耗时测量工具（normal/race/build/fullapp 阶段，分离进程防 job 上限）。
- `tests/v102-components-result.json`、`tests/v102-perf-final-result.json` — 结果存档。
- `tests/.perf-timing/` — before/after 计时原始数据（JSON/时长/进度；gitignore）。
- `.gitignore` — 新增 D 名下运行时数据目录模式（.v102c/.v102perf/.diag/.perf-timing）。