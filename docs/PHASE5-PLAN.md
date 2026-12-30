# TokenMonitor Phase 5 计划与边界(主代理制定)

> 状态:进行中。本文记录 Phase 5 的任务边界、文件所有权、协调点、已知问题与测试基线。
> 权威验收结论以最终 `docs/PHASE5-ACCEPTANCE.md` 为准。

## 〇、Phase 5 目标(一句话)

不加新功能;让现有软件达到**可长期稳定运行**的水平:并发可靠性、偶发测试根因、
Token 统计一致性、SQLite 长期稳定、SSE/多客户端、局域网安全、前端/WebView2 性能、
Windows 生命周期与单实例、设置热更新、≥60 分钟真实稳定性、HTTP 基准、代码质量、E2E、最终构建。

## 一、当前已知问题与测试基线(开工前记录)

### 测试基线(Phase 4 收尾,2026-12-29)
- `go test ./... -count=1` → 全绿(RUN2_EXIT=0;`docs/evidence/final-gotest-run2.txt`)。
- `go vet ./...` → 零警告。`wails build` → 成功(EXE 18,535,936 B,mtime 2026/12/29 06:20:07)。
- 前端 `vue-tsc --noEmit` + `vite build` → EXIT=0。
- 188 个测试函数(storage 24 / api 22 / collector/basalt 65 / 其余包)。

### 已知问题(Phase 5 要处理/核实)
1. **偶发测试 FAIL(最高优先级)**:`internal/collector/basalt` 的 `TestScenario26_MultiClientSingleFlight`
   (`config_test.go:272`)断言「4 并发 driver ~1s 内对 /slots 命中数 ∈ 2..25」。完整并行套件 CPU 争用下
   4 driver 可能全部并入单个 in-flight 请求 → 命中=1 < 下界 2 → 偶发 FAIL。run1 失败/run2 通过/单独 `-count=8` 8/8。
   **禁止**:删测试/跳过/弱化断言/强制串行/无限超时/大量 Sleep/自动重试掩盖。**必须**真定位根因。
2. **race 检测器未验证**:本机无 gcc/clang(在 PATH);但发现 **MSVC `cl.exe` 存在**(VS18 Community + VS2022 BuildTools)。
   需试 `CGO_ENABLED=1` + `CC=cl` + vcvars64 环境(子进程内,不改全局 PATH)能否跑 `go test -race`。
3. **--totals-file 两结论矛盾**:上阶段既称「默认开启(有 config 时,totals.py:21-39)」又称「当前部署未启用(启动 bat 未传)」。
   Phase 5 必须只读核实并解释二者关系(Basalt 0.10.0 / Lapilli 0.17.0,提交 1c40dc310a)。
4. **Go heap/goroutines 未测**:无 pprof 端点。Phase 5 稳定性测试需测;pprof/诊断路由不得在正式版对外开放。
5. **V100 SM 时钟瞬时 0**:驱动 582.99 + TCC 负载下 NVML 偶发返回 0(约 3/8 概率),应用透传(provider_nvml.go:208-213)。
6. **cache_hit_rate>1**:已修(两处上游污染:NULL 基线迁移 + writeCheckpointLocked 错误路径)。Phase 5 验证 `cached<=input` 不截断掩盖。
7. **network.port/bind_address 当前需重启**(`restart_required:true`)。Phase 5 §五要求实现安全 HTTP 重新监听(尽量热更)。
8. **channel_a.last_delta_requests / channel_b.adaptive_secs**:已修(直接调 Hub.ChannelAStatus()/ChannelBStatus())。Phase 5 验证真实值。

## 二、文件所有权(并发红线:每文件仅一个 owner;跨文件经协调点)

| Owner | 拥有文件 | 职责 |
|---|---|---|
| **A** | `internal/collector/collector.go`、`internal/collector/basalt/**`(含 metrics/) | Go 并发安全/竞争/偶发测试(TestScenario26)/采集器生命周期/single-flight/race 工具链 |
| **B** | `internal/storage/**` | SQLite/Token 统计/一致性/恢复/迁移/DB 性能(10万·100万·365天·EXPLAIN QUERY PLAN·WAL·checkpoint·busy_timeout·保留清理) |
| **C** | `internal/server/**`、`internal/api/**`(handlers.go/dto.go/netcache.go)、`internal/model/types.go` | HTTP/SSE/多客户端/局域网安全/API Key 泄露/IPv6/HTTP 基准/安全重新监听 |
| **D** | `frontend/src/**` | Vue/ECharts/WebView2 渲染性能/内存泄漏/图表释放/清理/主题/隐藏降频 |
| **E** | `main.go`、`internal/app/**`、`internal/config/**`、`internal/collector/hardware/**`(含 nvml/) | Windows 生命周期/单实例/关闭顺序/设置热更新(配置侧)/硬件采集性能/资源释放 |
| **F** | `tests/**`、`scripts/**`、`docs/evidence/**`(只读应用代码) | 独立 E2E/≥60 分钟稳定性/异常场景/性能数据收集(只报告,不改应用代码) |
| **lead** | `docs/**`、`go.mod/go.sum`、`wails.json`、集成冲突裁决、最终 `wails build` | 全项目审计/统一测试环境/边界/代码审查/最终验收 |

### 跨 owner 协调点(接口由 lead 定义;owner 实现,他人消费,不互改对方文件)
1. **设置热更新 / 安全重新监听**(最大跨切面):
   - **E(config.go)**:配置校验 + 补丁分类(哪些字段热更/哪些需重启)。提供 `ClassifyPatch` 类能力。
   - **C(server.go + handlers.go)**:重新监听机制(验证→新监听→切换→旧连接有序退出→SSE 重连);settings PUT 调用 E 的分类。
   - **A(collector.go)**:采集间隔热更(每 tick 重读配置,已实现)。
   - 端口占用 → 原监听继续 + 明确错误 + 不退出。
2. **model/types.go**:主 owner=C。**加法式扩展**(新字段/类型)任何 agent 可做但须在报告标注;改/删现有字段须先报告 lead。
3. **collector.go(Hub)**:owner=A。A 避免无必要的导出 API 变更;C(handlers)/E(app)消费 Hub。
4. **硬件采集(hardware/)**:owner=E。C 的 SSE system 事件消费硬件状态;A 关注 hub 扇出并发。

## 三、统一测试环境约定
- Go:`D:\go\bin\go.exe`(go1.27.5 windows/amd64)。每命令前缀 `$env:Path = "D:\go\bin;C:\Users\mixiaobu\go\bin;" + $env:Path`。
- 前端:`pnpm.cmd`(C:\Users\mixiaobu\AppData\Roaming\npm);`wails.exe`(C:\Users\mixiaobu\go\bin)。
- **agent 一律用 `go build ./...` + `go test`(不跑 `wails build`)**——避免覆盖运行中进程锁定的 `build\bin\TokenMonitor.exe`;最终 EXE 由 lead 用 `wails build` 统一构建。
- 测试用独立临时数据库 + httptest.Server,不碰用户 `%APPDATA%\TokenMonitor\`(monitor.db/mock.db/config.json)。
- 真实引擎 `127.0.0.1:9091` 只读(不停/不重启/不发推理/不调 totals-reset);监控 `127.0.0.1:9191`。
- 完整 `go test ./...` / `-shuffle` / `-count` 由 lead 在集成阶段统一跑;agent 跑目标包。

## 四、禁止事项(全程)
不加一级菜单/不重设计 UI/不自启动·保活·服务管理·能耗·收费·通知·账户·模型管理·远程控制·自动更新;
不删正式库与用户配置;不停止 Basalt/不改 Lapilli 配置/不删用户库;不盲目加新功能。
完成后停止,不进入 Phase 6。

## 五、最终交付验收基准(任务书 §十八,权威)

### `docs/PHASE5-ACCEPTANCE.md` 至少包括(18 项)
1. 全部已发现问题。 2. 根因与修复情况。 3. 偶发测试失败根因。 4. 100 次重复测试结果。
5. Race 检测实际执行情况。 6. 真实稳定性测试时长。 7. CPU 与内存实际数据。 8. Go Heap 变化。
9. goroutine 变化。 10. Windows 句柄变化。 11. SSE 多客户端结果。 12. HTTP 接口性能表格。
13. SQLite 性能与数据一致性。 14. 热更新支持情况。 15. 单实例行为。 16. --totals-file 真实结论。
17. 仍未解决的问题。 18. 最新 EXE 位置和大小。

### 最终回复明确回答(A–K 十一问)
- **A.** 原偶发测试失败是否找到真正根因?
- **B.** 是否仍存在已知竞争条件?
- **C.** 是否完成至少 60 分钟真实稳定性测试?
- **D.** 长时间运行是否发现内存或句柄泄漏?
- **E.** 多客户端是否增加后台实际采集频率?
- **F.** 所有设置是否可以直接热更新?
- **G.** Token 统计在重启和断线后是否正确恢复?
- **H.** 桌面窗口最小化后资源占用是否下降?
- **I.** 正式版本是否存在额外开放的调试接口?
- **J.** --totals-file 不传参数时究竟是否启用?
- **K.** 是否可以进入最终发布阶段?

> 所有结论须有真实测试证据;未执行的测试明确标记未执行;不因第二次运行通过就忽略第一次失败。
> 最终验证:`go fmt`/`vet`/`test -count=1`/`-shuffle=on -count=3` + 偶发测试 ×100 + race(支持时)+ 前端类型检查/生产构建/布局回归/E2E/稳定性 + `wails build` 替换 EXE(禁 go build 交付)。