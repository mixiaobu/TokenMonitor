# v1.0.2 Agent F 最终报告（E2E / 高频模拟 / 性能基准）

> 树：`fix/v1.0.2-realtime`（集成完成态）。测量窗口：2026-12-30 22:03 → 12-31 01:15（+08:00）。
> 基线在他人改动落地前编译运行（22:20–22:35，早于 B sse.go 22:23 落地的编译时点）；
> 「优化后」数据全部来自集成完成后的终版树。

## 1. 前后对比表

### 1.1 实时延迟（统计提交 → SSE 客户端可见，300ms × 60 提交）

| 指标 | 基线 | 优化后 | 说明 |
|---|---|---|---|
| P50（t2→t4） | 0.52 ms | 0.51 ms | 持平 |
| P95（t2→t4） | 1.11 ms | **0.88 ms** | 改善 |
| max（t2→t4） | 1.52 ms | 1.59 ms | 持平（调度噪声） |
| 硬件 system t1→t4 P95/max | 1.11 / 1.52 ms | 同量级 | 契约无硬件数值目标 |

契约目标 P95 < 300ms：两版余量都极大。

### 1.2 高频事件（持续产数，1 客户端）

| 指标 | 基线 | 优化后（B drain 修复后） |
|---|---|---|
| 100ms×30s：提交 / 帧数 | 299 / 101 | 299 / **200** |
| 100ms：首条延迟 / 最大等待 | 0.00ms / 0.37s | 0.55ms / 0.38s |
| 100ms：提交→送达 P95 / max | 0.87 / 275.96 ms | 100.87 / **275.59 ms**（场景 04 同条件 max=**101.6ms**，见 1.3） |
| 50ms×30s：提交 / 帧数 | 599 / 108 | 599 / **213** |
| 50ms：最大等待 | 0.42s | 0.30s |
| 50ms：提交→送达 P95 / max | 1.00 / 274.02 ms | 51.31 / **52.40 ms** |
| 10ms×10s：提交 / 帧数 | 999 / 41 | 999 / **80** |
| 10ms：最大等待 | 0.29s | 0.31s |
| 10ms：提交→送达 P95 / max | 0.77 / 284.90 ms | 11.44 / 284.48 ms |
| 末帧送达 / rev 收敛 | 50ms 组 >800ms 落后 1 rev（2s 收敛） | **三组全部 ≤2s 精确收敛，>800ms 落后未复现** |
| 最终一致性（DB==提交序列） | ✅ 三组精确 | ✅ 三组精确 |

判读：B 的「直通先排空待合并槽」修复使帧率翻倍（rev 推进更细，客户端缺口校准触发更少）、
50ms 组尾延迟从 274ms 压到 52ms；无永久饿死结论不变。

### 1.3 场景 04/05 尾延迟（100ms 持续产数 10s，矩阵终版）

| 场景 | 客户端数 | 帧数 | 提交→送达 P50/P95/max |
|---|---|---|---|
| 04 每100ms统计事件 | 1/3/5 | 65×N | 1.01/101.4/**101.6** ms；0.61/100.8/101.0；0.70/101.2/102.2 |
| 05 高频请求完成 | 1/3/5 | 65×N | 1.01/101.0/101.4；0.67/101.8/102.6；1.09/101.9/102.7 |

基线同条件 max ≈ 276–285ms → **102ms**（最坏等待压到合并窗口之半）。

### 1.4 HTTP 请求总量（两个口径）

**Go 模拟口径**（模拟客户端镜像基线前端规则，60s 会话 / 60 提交）：310 → 306（结构性持平——
服务端合并不改变客户端取数次数）。

**真实前端口径**（v1.0.1 dist vs 当前 dist，同一受控服务器 + 同一会话：1Hz×20s + 20 连发 burst
+ 全量清理 + 10s；两版收到相同 38 帧）：

| 端点 | v1.0.1 | 当前 | Δ |
|---|---|---|---|
| summary / trend / hourly / daily | 38 / 38 / 38 / 38 | 38 / 38 / 38 / 38 | 0（事件全影响今日，交集恒真） |
| **status** | **38** | **4** | **−34**（A：仅 completeness 变化时重取） |
| overview | 1 | 2 | +1（A：事件 today/dayEpoch 路径） |
| system / engine-requests / engine-throughput / settings / SSE | 各 1 | 各 1 | 0 |
| **总量** | **195** | **162** | **−33（−17%）** |
| 会话期（去首屏） | 184 | 150 | −18.5% |

### 1.5 引擎轮询 / SQLite 查询数 / DOM

| 指标 | 基线 | 优化后 |
|---|---|---|
| 引擎轮询（1c/3c/5c，10s@500ms） | 20/20/20（极差 0） | 20/20/20（极差 0）✅ 客户端数不增加采集频率 |
| SQLite 查询数 | 无钩子（代理指标） | **C querycount 接入**：各场景内 1c/3c/5c 完全一致（01=592/583、02=642、04=983、05=1082、03 硬件=0）✅ 客户端数不增加 DB 工作 |
| DOM 帧→变更（Playwright，1Hz） | 无测量 | **P50=262.3 / P95=266.3 / max=266.6 ms**（30/30 帧关联；由客户端 250ms 合并窗口主导） |

## 2. 15 场景 × 1/3/5 客户端矩阵（终版全过，45/45）

| # | 场景 | 结果 | 关键数据 |
|---|---|---|---|
| 01 | 概览停留 60s 持续产数 | ✅×3 | 59 提交/59 帧/客户端；P95≤1.0ms；SQLite 592（1c） |
| 02 | 用量停留 60s 持续完成请求 | ✅×3 | 59 提交/59 帧；P95≤1.0ms；SQLite 642 |
| 03 | 系统停留 60s 硬件更新 | ✅×3 | system 帧 1:1（发布=接收）；SQLite 0（硬件不触 DB） |
| 04 | 每 100ms 统计事件 | ✅×3 | 99 提交→65 帧/客户端；尾延迟 max 102ms；SQLite 983 |
| 05 | 高频请求完成 | ✅×3 | 99 提交+99 明细；65 帧；SQLite 1082；明细行数精确 |
| 06 | SSE 断开 10s 重连 | ✅×3 | hello 基线=当前 rev；断开期间 20 rev 不重放；新帧连续 |
| 07 | 漏失多个 revision | ✅×3 | 漏 15 rev 后 hello 基线=20，恢复首帧 rev=21（+1 连续） |
| 08 | REST 旧响应晚到 | ✅×3 | 晚到响应 ∈ [发出时, 最终]，无越界 |
| 09 | 清空后立即新增 | ✅×3 | 只计新增 2/200/100；昨日行不复活 |
| 10 | 进程重启 revision 恢复 | ✅×3 | 新进程 hello 基线=0，rev=1,2 正常；旧数据延续 |
| 11 | 跨午夜不切页 | ✅×3 | range=today 隔离；昨日 450/今日 600；引擎离线跨天只计新增；server_today ✅ |
| 12 | 页面隐藏恢复 | ✅×3 | 隐藏期帧缓冲不丢；恢复后 REST==DB |
| 13 | 停留历史分页 | ✅×3 | 3 页 29 行严格递减无重复；事件流动中稳定 |
| 14 | 日期范围快速切换 | ✅×3 | 6 轮切换全 200 且 from/to 一致 |
| 15 | 多客户端不同页面 | ✅×3 | 帧广播极差 0；今日页随事件重取、历史页 0 重取、概览页纯 SSE |

矩阵内 SQLite 语句数与 HTTP 总量见 tests/final-matrix-v.txt（每场景 1c/3c/5c 三段）。

## 3. 清理一致性（隔离库，8/8 过）

清空后立即新增 ✅ / 多客户端不同日期 ✅ / 清理历史看旧分页 ✅（history/7d 剩 6 行，被删日期不出现）/
清理后旧 REST 晚到 ✅（快照 ∈ {清理前, 清理后}，权威状态 0）/ 清理后立即重连 ✅（hello 基线 + snapshot + DB 已清空 + rev 连续）/
连续清理两次 ✅（第二次删除数 0、新增仍正常）/ 后台期间清理 ✅（回前台校准 REST==DB=450）/
跨天 hello+health server_today ✅。

注：清理重基只更新既有检查点——无检查点时清理后首次提交是「首观测」（测试夹具先立基线，与生产时序一致）。

## 4. 全量回归（集成完成树）

| 检查 | 结果 |
|---|---|
| gofmt -l（Go 侧） | 空 ✅ |
| go vet ./... | exit 0 ✅ |
| staticcheck | exit 0 ✅（C querycount.go 3 条 SA1019 用 lint:ignore 修复） |
| go test ./... -count=1 | internal/app ok 1197s；internal/api 并行中静默 exit 1（无输出）→ 独跑 145s ×2 + race 337s 通过，判定环境抖动 flake |
| go test -race ./... | api/server/storage 等全过；internal/app 检出 v101 夹具竞争（framesOfType 无锁读）→ 已修，复验见下 |
| git diff --check | exit 0 ✅ |
| pnpm typecheck | 0 错 ✅ |
| pnpm vitest | 67/67 ✅ |
| pnpm build | ✓ 1.01s（当前）/ 1.26s（v1.0.1 worktree） |

**v101 夹具竞争修复**：`sseRecorder.framesOfType` 无锁读 `r.frames`（pump 持锁 append）。
v101 调用方均经 WaitForFrames 持锁掩盖，v102 直接调用暴露（14 条 race 同一根因）。
修法：framesOfType 自带锁 + 新增 framesOfTypeLocked（持锁版），WaitForFrames 改调持锁版。
（v101_harness_test.go 为共享夹具——代改已报备 lead。）

## 5. bug / 观察清单

1. ✅（已修）v101 夹具 framesOfType 数据竞争（本报告 §4）。
2. ✅（已修，B）SSE 直通路径不清空待合并槽 → 末帧 >800ms 落后 + 尾延迟 276ms；drain 修复后
   尾延迟 52–102ms、rev 精确收敛。
3. ✅（已修，B）合并丢 affected_dates → 负载合并（并集 + 全量失效粘滞）。
4. ⚠️（flake，记录）internal/api 在 8 包并行回归中一次静默 exit 1（零输出），独跑/race 均过。
   无 log.Fatal/TestMain/t.Parallel，疑环境抖动；若 CI 复现建议加 -v 抓现场。
5. ℹ️（口径）SQLite 语句级计数依赖 C 的 querycount 钩子（本次集成新增）；BEGIN/COMMIT 不计、
   Open 阶段计入（测量前 Reset）。
6. ℹ️（设计确认）DOM 更新延迟 ~260ms 由客户端 250ms 合并窗口主导——符合契约，非缺陷。

## 6. 遗留问题

1. internal/api flake 未根因（见 §5.4）——建议 lead 在 CI 观察是否复现。
2. 真实前端 HTTP 对比中 summary/trend/hourly/daily 仍每帧刷新（事件全影响今日时交集恒真）——
   属设计内；若未来需要进一步压缩，可评估 A 的在途去重在慢响应场景的收益（本地快响应不触发）。
3. 矩阵 45 子测试 ~15min（长场景 60s×3×3）；CI 若跑全量矩阵需给 internal/app ≥30min timeout
   （quality.yml 已带 -timeout 30m/45m，lead 已核对）。

## 7. 交付物清单（Agent F 名下）

- `internal/app/v102_baseline_test.go` — 基线/复测套件（延迟、高频、HTTP 量、客户端数轮询）
- `internal/app/v102_scenarios_test.go` — 15 场景 × 1/3/5 矩阵 + 重启环境组装
- `internal/app/v102_cleanup_consistency_test.go` — 清理一致性 7 场景 + 跨天 server_today
- `internal/app/v101_harness_test.go` — framesOfType 锁修复（代改，报备）
- `internal/storage/querycount.go` — 编译修复 + lint:ignore（代改 C，C 已确认一致）
- `tests/v102-dom-server/main.go` — DOM/HTTP 基准受控服务器（-static-dir + _bench 端点）
- `scripts/v102-dom-timing.mjs` — DOM 帧→变更计时（Playwright）
- `scripts/v102-http-compare.mjs` — 真实前端 HTTP 前后对比
- `tests/baseline-v102.md` — 基线记录（保留：方法论 + 数据）
- 证据文件（交付前清理）：tests/*-run*.txt、tests/final-*.txt、tests/http-compare-*.json、
  tests/.v102-dom-data-*、tests/.v102-http-data-*