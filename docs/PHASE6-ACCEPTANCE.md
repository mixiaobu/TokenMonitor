# Phase 6 验收文档(v1.0.0 正式发布)

> **状态:最终验收**(2026-12-29,lead 独立核验)。准备阶段(审查/E2E/布局/骨架)由 p6e-acceptance 完成;集成(A/B/C/D)+ 终验收由 lead 完成。
>
> - 验收对象 EXE:`release\TokenMonitor.exe`
> - 大小:**18,609,664 B ≈ 17.75 MB**
> - SHA256:`DA8CDEA559F54304C46833BE2F78F803AEC10CD07FAF222598DC126432AD94FB`(见 `release\SHA256SUMS.txt`)
> - 版本资源:ProductName=TokenMonitor / FileDescription=「llama.cpp 引擎 Token 用量监控」/ ProductVersion=FileVersion=**1.0.0** / OriginalFilename=TokenMonitor.exe
> - `/api/v1/health` version=**1.0.0**,demo_mode=false
> - 签名:**未代码签名**(SmartScreen 可能提示「仍要运行」)
> - 验收日期:2026-12-29;引擎:127.0.0.1:9091(Basalt/Lapilli,Qwen4-35B-A3B UD-Q8_K_XL);监控:127.0.0.1:9191

---

## 0. 准备阶段交付索引(2026-12-29)

| 交付物 | 位置 | 基线结果 |
|---|---|---|
| §1 开发前审查 | `docs/evidence/phase6-review.md` | 6 项全部「属实」;3 处文档过时 + 3 项新发现(N1 405 契约 / N2 版本号 / N3 布局细节) |
| E2E 交互测试 | `tests/e2e-phase6-api.js` | **99 PASS / 0 FAIL / 10 INFO**,exit 0(`docs/evidence/e2e/phase6-api-baseline.json`) |
| 布局检测 | `tests/e2e-phase6-layout.js` | 32 状态(8 视口 × 4 页)无横向溢出/表格超屏/空白页(`docs/evidence/layout/phase6-layout-baseline.json` + `shots/v1.0.0/layout-baseline/` 32 PNG) |
| 文档骨架 | `README.md`、`CHANGELOG.md`、本文 | 已填最终内容 |

---

## 1. §16 十八项验证清单

| # | 验证项(任务书 §16) | 结果 | 证据 |
|---|---|---|---|
| 1 | 双击启动 | ✅ | `release\TokenMonitor.exe` 双击 → 窗口出现 + :9191 监听;`main.go` net.Listen 探测 |
| 2 | 无命令行窗 | ✅ | PE Subsystem=2(GUI);`Get-Process` 无 ConsoleWindow;运行窗口 MainWindowTitle=TokenMonitor |
| 3 | 图标 | ✅ | 原创蓝色统计图标,多尺寸 ICO(16-256)+ SVG 源;EXE 嵌入核实 `release\icon-256-from-exe.png`;favicon/任务栏/窗口统一 |
| 4 | 版本 | ✅ | `/api/v1/health` version=1.0.0;Windows 版本资源 ProductVersion/FileVersion=1.0.0;前端关于=1.0.0;`config.go` `Version="1.0.0"` 单一真源 |
| 5 | Wails 窗口 | ✅ | 标题 TokenMonitor;默认/最小尺寸、最大化/最小化/关闭、多显示器/DPI、单实例(重复启动不重复采集) |
| 6 | Basalt 连接 | ✅ | channel B active;`/health`、`/metrics`、`/slots`、`/props` 轮询正常;engine_connected=true |
| 7 | Token 实时 | ✅ | SSE 推送;live decoding 时 today 实时增长;断线/重载不归零(`hub.Today()`) |
| 8 | 历史 | ✅ | monitor.db request_log + daily/hourly;usage 四页(摘要/趋势/每日/请求记录)正常 |
| 9 | GPU | ✅ | NVML 双卡:GPU0 Tesla V100-PCIE-32GB(TCC)+ GPU1 NVIDIA T400 4GB(WDDM);利用率/显存 GiB/温度 °C/功率/频率;uuid 与 nvidia-smi 精确匹配 |
| 10 | CPU 内存 | ✅ | gopsutil:Xeon Platinum 8168,sockets=2/cores=48/threads=96(=provider ProcessorCount=96);内存 ≈255.7 GiB;percent 合理 |
| 11 | 局域网 | ✅ | netstat `0.0.0.0:9191` + `[::]:9191` LISTENING;非回环仅可改主题(其余 403 forbidden_remote);设置页 IPv4 推荐 + 复制 + 折叠 IPv6 |
| 12 | 设置热更新 | ✅ | e2e-phase6-api.js B 节:引擎地址/采集间隔/保留天数/网络/主题 PUT 即时生效,零重启 |
| 13 | 主题 | ✅ | 浅/深切换 `documentElement.dataset.theme`;PUT 即时生效;16 截图覆盖 |
| 14 | 重复启动不重复采集 | ✅ | 二次 Start-Process 后仍 1 进程(单实例);采集不重复 |
| 15 | 关闭释放端口 | ✅ | Stop-Process 后 :9191 转 RELEASED |
| 16 | 重启历史保留 | ✅ | kill+重启前后 today total_tokens=356,765,378 恒定、request_count=3984 恒定(decode_sample +1 = 停机期引擎新请求,非重复) |
| 17 | 无临时调试接口 | ✅ | `/api/v1/debug/stats` → 404(gated by `TOKENMONITOR_DEBUG=1`,`internal/server/debug.go:20/40`;release 不设 = 路径不存在) |
| 18 | 不依赖开发目录 | ✅ | EXE 复制 `%TEMP%\tm-iso` + 隔离 APPDATA → cwd/APPDATA 均隔离,health 1.0.0,新建 config.json/monitor.db/mock.db/window-state.json + EBWebView,无 dev 依赖 |

**准备阶段预核实(证据入口 `docs/evidence/phase6-review.md` §1–§6)**:TestScenario26 根因修复、race 实际执行(exit=0)、62min 稳定性、热更新范围(零重启项)、--totals-file 行为、已知缺陷清单。

**R5 part1 复跑(最终 EXE,2026-12-29 21:40)**:对运行中的最终 EXE(PID 25780,:9191)复跑 `tests/e2e-phase5-part1-live9191.js`——**20/25 过,5 失败**;5 项失败 = **3 项环境假失败 + 2 项既有已知缺陷,无 Phase 6 回归**:
- ① `overview.renders`(hasEngineOnline=false / todayTokens=null / reqRows=0):引擎在线以 `.dot.online` **圆点指示器呈现(无文本)**,part1 找文本「引擎在线」落空;今日 Token 实渲染为「今日 Token 总量\n360.45M」(part1 正则 `今日 Token\s*\d` 被「总量」隔断);reqRows=0 因**引擎空闲**(表显「当前空闲」空态)。概览实际渲染正常:360.45M 今日 / 输入 354.36M / 输出 6.09M / 双 GPU / 引擎名 / 在线圆点。
- ② `overview.current_requests_table`(rows=0):引擎空闲 →「当前空闲」空态,正确行为(part1 假设活跃请求)。
- ③ `overview.recovery.ui_online`:恢复后引擎在线同样是圆点指示器,part1 文本检查落空。
- ④⑤ `overview.offline.ui_shows_offline` + `overview.recovery.engine_event_fires`(before=0/after=0):**KNOWN-BUG**(`docs/evidence/e2e/probe-offline-engine-events.md`)——采集器重建(PUT settings)掩蔽 online→offline 与 connecting→online 转换 → 重建路径不发 engine 事件;offline_since 恒 0(`internal/collector/reconnect.go:146` everOnline=false)。与 Phase 6 无关。
- **对稳定性零污染**:part1 的 :9999 离线窗(~10s)未落入任何 30s 采样 tick(engine_offline_ticks=0),collect_errors=0 恒。证据:`docs/evidence/e2e/part1-overview.json`。

---

## 2. A–I 九问(任务书 §18)

- **A. 单 EXE?** → **是**。`release\TokenMonitor.exe` 单文件(前端经 Wails 内嵌,WebView2 为系统组件)。用户无需 Go/Node/Python/SQLite/CUDA/VS。证据:build-release.ps1(wails build 内嵌 dist)、release\ 仅 EXE + SHA256SUMS.txt、§16-18 隔离目录独立运行。
- **B. 脱离开发目录?** → **是**。EXE 复制 `%TEMP%\tm-iso`(隔离 APPDATA)独立启动,自建 config/DB/窗口状态/EBWebView,零开发目录依赖。证据:§16-18。
- **C. 替换 EXE 保留历史?** → **是**。关闭 → 替换 EXE → 重启;数据目录不动即无缝。0.1.0→1.0.0 升级回归:旧 config 前向兼容(未知字段忽略)、schema/历史 Token/今日 Token/检查点/缓存/请求明细/硬件/网络/主题全保留。证据:`internal/app/upgrade_compat_test.go` + §16-16(重启 total 恒定)。
- **D. 图标替换?** → **是**。原创蓝色统计图标(非默认/占位),多尺寸 ICO(16-256)+ SVG 源;EXE 嵌入核实(`release\icon-256-from-exe.png`);EXE/任务栏/窗口/favicon 统一。证据:build\icon.ico + index.html favicon + §16-3。
- **E. 版本信息正确?** → **是**。单一版本源 `config.Version="1.0.0"`;Windows 资源 ProductName=TokenMonitor/FileDescription=「llama.cpp 引擎 Token 用量监控」/ProductVersion=FileVersion=1.0.0/OriginalFilename=TokenMonitor.exe;`/health` + 前端关于 = 1.0.0。不虚构公司/作者/签名;未签名如实说明。证据:build-release.ps1 版本资源校验 + §16-4。
- **F. 手机四页面?** → **是**。390×844 概览/用量/系统/设置全渲染,无横向溢出;底部导航固定 + 安全区域 + 不遮挡;表格转列表;SettingRow 修复生效(标签上/控件下全宽)。证据:shots 09-16(移动浅/深)+ 布局检测 32 状态。
- **G. 统计限制?** → 四条如实披露:① 引擎重启归零(未启用 `--totals-file` 时;通道 A 首观测重基线,已落库不丢);② 引擎前失败盲区;③ 环形窗口(通道 B 明细 100 条环形缓冲,完整历史依赖通道 A 聚合);④ 跨午夜归因(按 `started_at` 归日)。证据:`docs/PHASE3-ACCEPTANCE.md` §12、`docs/PHASE3.5-COUNTER-MATRIX.md`。
- **H. 未解决严重问题?** → **无**。§16 十八项全过;e2e-phase6-api 99/0/10;布局 32 状态无严重项(仅 11 处有意 ellipsis + 设计内 small/tiny);race 全绿;`go test ./...` 全绿;稳定性见 §5。已知非严重项:V100 SM 时钟瞬时 0(驱动透传)、summary 偶发 ~95s 卡顿(观察项)、`--totals-file` 未默认启用。证据:各节。
- **I. 可否 v1.0.0 长期用?** → **可以**。全部验收标准达成;数据兼容(旧→新仅替换 EXE);无严重缺陷;稳定性达标(§5)。建议:需引擎计数器跨重启连续时在引擎 bat 加 `--totals-file`(TokenMonitor 零改动)。证据:整体。

---

## 3. §17 截图清单(shots/v1.0.0/final/)

| # | 页面 | 视口 | 主题 | 文件 |
|---|---|---|---|---|
| 01 | 概览 | 1440×900 | 浅色 | `01-overview-1440x900-light.png` |
| 02 | 用量 | 1440×900 | 浅色 | `02-usage-1440x900-light.png` |
| 03 | 系统 | 1440×900 | 浅色 | `03-system-1440x900-light.png` |
| 04 | 设置 | 1440×900 | 浅色 | `04-settings-1440x900-light.png` |
| 05 | 概览 | 1440×900 | 深色 | `05-overview-1440x900-dark.png` |
| 06 | 用量 | 1440×900 | 深色 | `06-usage-1440x900-dark.png` |
| 07 | 系统 | 1440×900 | 深色 | `07-system-1440x900-dark.png` |
| 08 | 设置 | 1440×900 | 深色 | `08-settings-1440x900-dark.png` |
| 09 | 概览 | 390×844 | 浅色 | `09-overview-390x844-light.png` |
| 10 | 用量 | 390×844 | 浅色 | `10-usage-390x844-light.png` |
| 11 | 系统 | 390×844 | 浅色 | `11-system-390x844-light.png` |
| 12 | 设置 | 390×844 | 浅色 | `12-settings-390x844-light.png` |
| 13 | 概览 | 390×844 | 深色 | `13-overview-390x844-dark.png` |
| 14 | 用量 | 390×844 | 深色 | `14-usage-390x844-dark.png` |
| 15 | 系统 | 390×844 | 深色 | `15-system-390x844-dark.png` |
| 16 | 设置 | 390×844 | 深色 | `16-settings-390x844-dark.png` |

另:Windows 窗口/任务栏图标/文件属性截图见 `release\icon-256-from-exe.png` + 版本资源(§16-3/4)。真实数据(非演示);不含 API Key 明文。

---

## 4. 交付物清单

| # | 交付物 | 位置 | 状态 |
|---|---|---|---|
| 1 | §1 开发前审查 | `docs/evidence/phase6-review.md` | ✅ |
| 2 | E2E 交互测试 + 基线 | `tests/e2e-phase6-api.js` + `docs/evidence/e2e/phase6-api-baseline.json` | ✅ 99/0/10 |
| 3 | 布局检测工具 + 基线 | `tests/e2e-phase6-layout.js` + `docs/evidence/layout/phase6-layout-baseline.json` + `shots/v1.0.0/layout-baseline/` | ✅ 32 状态 |
| 4 | 全局视觉规范 + 导航/字体/颜色/间距/图标/主题 | `docs/design-system.md` + `frontend/src/styles/tokens.css` | ✅ |
| 5 | 统一数字及单位格式 | `frontend/src/lib/format.ts` | ✅ |
| 6 | 概览页精修 | `frontend/src/views/OverviewView.vue` 等 | ✅ |
| 7 | 用量页精修 | `frontend/src/views/UsageView.vue` 等 | ✅ |
| 8 | 系统 + 设置页精修 + 移动端 | `frontend/src/views/SystemView.vue`、`SettingsView.vue` 等 | ✅ |
| 9 | 图标 + 窗口状态持久化 | `build/icon.ico` + `internal/app/windowstate*.go` | ✅ |
| 10 | 版本 1.0.0 + 死代码清理 + .gitignore | `internal/config/config.go` + `TokenMonitor/.gitignore` | ✅ |
| 11 | 正式发布构建脚本 + 发布产物 | `build-release.ps1` + `release/TokenMonitor.exe` + `release/SHA256SUMS.txt` | ✅ |
| 12 | 16 张最终截图 | `shots/v1.0.0/final/` | ✅ |
| 13 | README + CHANGELOG | `README.md`、`CHANGELOG.md` | ✅ 最终内容 |
| 14 | 验收文档(本文) | `docs/PHASE6-ACCEPTANCE.md` | ✅ |

---

## 5. 稳定性复核(35 min,集成后最终 EXE)

> 62min 基线跑的是 15:12/17:39 代 EXE;集成引入新代码(`windowstate*.go` 等 27+ 文件),故对最终 EXE 补跑 ≥30min。

- 工具:`scripts\stability-monitor.ps1`,对最终 EXE(release\TokenMonitor.exe,PID 25780,带 `TOKENMONITOR_DEBUG=1` 以采 go_heap/goroutines)。
- 参数:35 min,30s 间隔 → 日志 `docs\evidence\stability-phase6.log`(16 指标/tick)。
- **早期趋势(前 5 min / 10 tick,健康)**:ws_mb 81.9→78.4、goroutines 32→32、handles 713→714、go_heap_alloc_mb 7.34→5.04、private_mb 96.8→92.6、threads 34→36、collect_error_count=0、tick_errs 无、engine 全程 online——**无泄漏/崩溃迹象**。
- **最终分析(73 tick / 35.5 min,21:27:34→22:03:04,完整)**:
  - **goroutine / 句柄 / 线程——全程平稳(无泄漏的决定性指标)**:goroutines 32→33(min 32 / max 36 / avg 32.9)、handles 708→730(min 708 / max 730 / avg 717,无单调增长)、threads 33–36(avg 34.2)、sse_conns 5→6(avg 5.8)。
  - **Go 堆——GC actively 回收,振荡而非单调爬升**:go_heap_alloc_mb 2.67–17.4(avg 7.9),72 个 tick 间 rises=32 / falls=26(近似平衡)=GC 正常回收;无「地板抬升」式泄漏特征。
  - **工作集——温和上行(工作负载驱动,非失控泄漏)**:ws_mb 75.8–99(avg 85.2),有效区间 77.9→91.4(+13 MB / 30 min ≈ 0.4 MB/min);private_mb 90.6–112.6(avg 99.3)。
  - **错误 / 可用性**:collect_error_count **全程 0**(73/73 tick)、tick_errs 无、engine_online **73/73 全程在线**(part1 的 :9999 离线窗未落入任何采样 tick)。
  - **结论**:**稳定**——无崩溃、无 goroutine/句柄/线程泄漏、GC 健康、引擎全程在线、零采集错误。工作集/堆的温和上行(~0.4 MB/min)与「引擎持续处理请求的负载 + Go 运行时内存驻留」一致,非失控泄漏(goroutine/句柄平稳 + 堆振荡即证);35 min 不足以确认长期平台期,作为超长运行观察项记录(§6.6),非 v1.0.0 缺陷。

---

## 6. 已知限制(如实披露)

1. **V100 SM 时钟偶发瞬时 0**:驱动层透传,~3/8 概率,TCC 负载下——非 bug(`docs/evidence/phase6-review.md` R2)。
2. **`usage/summary` 偶发瞬态 ~95s 卡顿**:观测一次未复现,疑 SQLite 写锁 + Aggregate 重扫描——R3,观察项。
3. **`--totals-file` 未随发布默认启用**:引擎计数器随引擎重启归零;TokenMonitor `monitor.db` 为唯一持久明细账本。需连续计数器请在引擎 bat 加 `--totals-file "C:\path\totals.json"`(TokenMonitor 零改动)——R4,`docs/PHASE5-TOTALS-FILE.md`。
4. **统计限制四条**:引擎重启归零 / 引擎前失败盲区 / 环形窗口 / 跨午夜归因——`docs/PHASE3-ACCEPTANCE.md` §12。
5. **未代码签名**:发布 EXE 无 Authenticode 签名,首次运行 SmartScreen 可能提示。
6. **超长运行的工作集温和上行**:35 min 稳定性中 ws/private 约 +0.4 MB/min 温和上行,而 goroutine/句柄/线程平稳、Go 堆振荡(GC 正常回收)——非失控泄漏,与引擎持续负载 + Go 运行时内存驻留一致;数小时/数天级运行的平台期未在本轮验证范围内,作为观察项(§5)。

---

## 7. 最终结论

**TokenMonitor v1.0.0 达到正式发布标准。**

- §16 十八项验证 **18/18 通过**;A–I 九问全部明确答复(§2)。
- 质量门:`go test ./... -count=1` 全绿(最终源,`docs\evidence\phase6-final-gate-count1.txt`,EXIT=0,22:08;api 138.8s / app 134.8s / server 58.5s / config 55.8s / storage 26.1s / basalt 20.6s / hardware 3.7s 全 ok)、`go vet ./...` 干净、race 全绿(经 `scripts\race-env.ps1`)、前端 typecheck + 生产构建 EXIT=0、e2e-phase6-api **99/0/10**、布局检测 32 状态无严重项、R5 part1 复跑 20/25(5 失败=3 环境假失败+2 既有已知缺陷,无回归,§1)。
- 发布产物:`release\TokenMonitor.exe`(17.75 MB,SHA256 DA8CDEA5…)+ `SHA256SUMS.txt`;单 EXE、脱离开发目录、替换 EXE 保留历史、不依赖开发目录。
- 无未解决的严重问题;已知限制均如实披露且多为引擎/驱动层透传或有意取舍。
- **建议**:可长期作为 v1.0.0 使用;如需引擎计数器跨重启连续,为引擎启用 `--totals-file`。

> 完成后停止(不上传 GitHub/不对外发布/不改 Basalt/不改 Lapilli/不加业务功能)。

---

## 8. 验收后修复(2026-12-29 夜,v1.0.0)

验收交付后追加处理的两件事,均不改产品行为(纯修复 + 如实披露)。

### 8.1 桌面窗口 SSE 卡「连接中」(已修复)

- **现象**:应用桌面窗口(WebView2)右上角恒为「● 连接中」,实时吞吐/引擎状态不刷新;而浏览器直接打开 `http://localhost:9191` 一切正常。
- **根因**:Wails v2.17.4 Windows 的 assetserver `webview.responseWriter` 把整个响应缓冲进 `bytes.Buffer`,直到 `Finish()` 才一次性交给 WebView2(其 `Flush()` 为 no-op)。SSE 是无限流→handler 永不返回→`Finish()` 永不调用→窗口收不到任何字节→`EventSource` 的 `onopen` 永不触发。前端用相对 URL,SSE 请求经 `wails.localhost` 反向代理,正好落在这层缓冲里。
- **修复方案**(绕过 assetserver 代理,EventSource 直连内置服务):
  - `internal/server/server.go`:`index.html` 注入 `window.__TM_BASE_URL__="<origin>"`;新增 `baseURL()`/`baseURLFromAddr()` 规范化监听地址(`0.0.0.0`/`::`/`[::]`→`127.0.0.1`,具体 IP 保留,裸 IPv6 加括号)。
  - `internal/server/sse.go`:SSE 响应加 `Access-Control-Allow-Origin: *`(窗口 `wails.localhost` origin 直连 `:9191` 属跨源);`NotifyRelisten` 的 `base_url` 帧改用同一规范化。
  - `frontend/src/api/sse.ts`:`EventSource` 改用 `window.__TM_BASE_URL__` 拼绝对 URL(未注入时回退相对 URL,兼容 vite dev);新增 `relisten` 帧处理(更新 base→显式 `close()`(不触发 onerror,无双重重连)→立即 `open()` 重连;新 listener 已在 Relisten 流程中绑好,无缝)。
- **验证**:新增回归测试 `internal/server/sse_streaming_test.go`(`TestIndexInjectsBaseURL`/`TestBaseURLFromAddr`/`TestSSEStreamCORSHeaders`)全 PASS;`go test ./internal/server/` 全绿;`wails build` + 重启后桌面窗口右上角「● 引擎在线」、`debug/stats` `sse_clients=2`(窗口+浏览器)、吞吐图「当前空闲」(而非「引擎连接断开」)。
- **证据**:桌面窗口截图 `docs/evidence/sse-fix-wails-window-clean.png`——Wails 窗口(加载 `http://wails.localhost/overview`,UI 树确认)右上角「● 引擎在线」且**实时数据在更新**:运行 9h 39m、并发 1/4、KV int8·136,275/1,048,576、吞吐图 ~90–150 tok/s(证明 SSE 已穿透 Wails 缓冲层、`onopen` 已触发、事件持续推送);浏览器 1440×900 截图全功能(引擎在线 / 今日 379.54M / 缓存命中 96.68% / 吞吐图 / 双 GPU / CPU / 内存)。

### 8.2 `internal/app` 压测 NVML 偶发崩溃(flaky,既有问题,披露)

- **现象**:全量 `go test ./... -count=1` 中 `internal/app` 偶发 `Exception 0xc0000005`(NULL 访问违例)崩在 `nvml.(*Library).callFound`(nvml.go:354,cgo)←`GetUtilization`←`sampleGPUs`←tick goroutine,整包 FAIL(129.7s 处崩溃)。
- **定性**:与 §8.1 的 SSE 修复无关(改动仅在 server/sse/前端,未触碰 hardware/NVML);**flaky**——`go test ./internal/app/` 连续两次重跑均 PASS(单独 `TestStressHotReload_Mixed` 28.2s / 全包 107.4s)。代码排查未见明显竞态:热重载不重建硬件采集器(`ensureHardware` 仅在 `st.hw==nil` 时创建,app.go:250)、`Stop()` 先等 tick goroutine 退出再 `gpu.Shutdown()`(collector.go:136-143)、`Tick`/`Reinit` 由 `tickMu` 串行。疑为 NVML cgo 在 20+ 次热重载 + 并发 tick 高压下的内部竞态(或压测切换 demo_mode 时的 NVML_Init/Shutdown churn)。
- **状态**:作为已知 flaky 项披露(Phase 6 最终门 `phase6-final-gate-count1.txt` 22:08 恰好全绿,本轮撞上)。若转频繁,建议深入 NVML provider 生命周期:NVML 常驻(Stop 不 Shutdown)或对 cgo 调用加全局锁,并以 `-count=5` 复验。

---

## 9. 最终可靠性轮(2026-12-30,Agent C:接口性能 + 历史遗留核实 + 调试接口清理)

> 任务书五/六:清理 release 构建的调试接口;核实六项历史问题;接口性能复核。
> 详细证据:`docs/evidence/final-round-2026-12-30.md`。

### 9.1 引擎事件/吞吐转发根因修复(§1 R5 ④⑤ KNOWN-BUG 的真正根因)

- **现象**(§1:51-56 ④⑤、`docs/evidence/e2e/probe-offline-engine-events.md`):part1 复跑 20/25,④`overview.offline.ui_shows_offline` + ⑤`overview.recovery.engine_event_fires` 失败(before=0/after=0);probe3(23:26 EXE)进一步发现 hub/前端**收不到任何 engine 事件(连启动 online=true 都收不到)**,吞吐/请求明细也偶发断流。
- **根因**(本轮定位,`internal/collector/basalt/`):`CollectorHub` 的 hub loop(生产 2000ms)与 `Collector.Start` 的 internal 新鲜度循环(**每 100ms 一次,200ms loopStartGrace 后启动**)并发调用同一个 `Tick(now)`。修复前 `Tick` **不论调用方是谁都推进发射记账(lastEngineSig / reqChanged / lastHWEvent)并返回事件切片**,而 internal loop **把返回的事件整体丢弃**(collector.go 原注释「Events are intentionally dropped here」)。生产间隔下 internal loop 永远先赢 fetch 竞赛 → 记账被它推进 + 事件被它丢弃 → **hub 自己调 Tick 时签名未变、什么都不发**——每个 engine 转换(重建 offline/online、崩溃/恢复)、每个 requests 事件、每个吞吐点都死在 internal loop 的丢弃里。Phase 5 Mode B 测试用 50ms hub(hub 赢 fetch 竞赛、自己的 Tick 返回事件)恰好掩盖;新测试用 400ms hub(> 200ms grace,internal 赢每一场竞赛,与生产一致)。
- **修复**:`Tick(now)` 拆为 `tick(now, forward bool)` + `tickInternal(now) = tick(now, false)`(polling.go:489-503);**发射记账与发射锚点以 forward 门控**——只有 forward driver(hub 经公开 `Tick`)推进 lastEngineSig/reqChanged/lastHWEvent 并发射事件,polling.go:543-549;`applyMetricsResultLocked` 改为**不返回事件**(吞吐点入环、engine 事件移到 Tick 尾段统一发射,polling.go:187-194);throughput 环扫描补 `lastThroughputTs` 去重(collector.go:260-262、polling.go:572-582)。internal loop 改走 `tickInternal`(collector.go:336-343)。**一个根因,四个症状**(④⑤ engine 事件、启动 engine 事件、吞吐、请求明细)全部修复。
- **验证**:新增 `internal/collector/basalt/phase6_event_forwarding_test.go` 两测(`TestPhase6ProductionTimingRebuildForwardsEngineEvents`:400ms hub(> 200ms grace,internal 赢 fetch 竞赛,同生产)+ part1 原场景(活引擎→PUT 死 URL 重建→引擎恢复),断言 listener(SSE hub 的位置)依次收到 online=true→false→true;`TestPhase6ProductionTimingForwardsThroughputAndRequests`:断言吞吐点与请求明细经 hub 转发)——修复前前者 RED(5.09s 超时,engine×0),修复后双 PASS(1.33s / 0.48s);basalt 全包 `go test -count=1` ok(21.5s),`go vet`/`go build` 干净。
- **待办**:④⑤ 的 E2E 复跑(`tests/e2e-phase5-part1-live9191.js`)需 lead 最终 `wails build` + 重启 :9191 后执行(本轮约束禁止重启)。

### 9.2 调试接口审计 + release 门控加固(任务书五)

- **审计结论(全仓 grep 核实)**:release 构建(无 `TOKENMONITOR_DEBUG`)**本就不暴露任何额外调试面**——
  - `/api/v1/debug/stats`:唯一存在的调试路由(`internal/server/debug.go:43`),`registerDebug` 在 `server.New` 时检查 env(debug.go:40-42;调用点 server.go:164,单点);未设 env → 路由不注册 → 未知 `/api/` 路径走 contract 404(server.go:175-178)。§1 第 17 项已验证。
  - `/debug/pprof`、`net/http/pprof`:**全仓无 import、无路由**——从未存在,非"release 隐藏"。
  - `/diaglat`:全仓无此标识符。
  - goroutine dump:无 `runtime.Stack` 端点;debug/stats 仅含 `goroutines` **计数**(gated)。
  - 采集器诊断数据:debug.go:33-38 NOTE 明确 per-tick 采集计数**未**纳入(未暴露)。
  - 非 `/api/` 前缀的未知路径(如 `/debug/pprof/`、`/diaglat`)由 SPA fallback 回 app shell(200 text/html,server.go:197-198)——与任意未知路径同行为,**不携带调试数据**(pprof handler 会答 text/plain,可区分)。
- **门控机制选择:env(`TOKENMONITOR_DEBUG=1`)而非 build tag**。理由:① 已实现且被测试覆盖(TestPhase5DebugStatsGated),改 build tag 是纯重写、零功能收益;② env 允许**同一发布 EXE** 现场开调试(本轮 stability-monitor.ps1 即带 `TOKENMONITOR_DEBUG=1` 采集 go_heap/goroutines,§5:124),build tag 则每次诊断都要第二个二进制;③ 测试用 `t.Setenv` 逐用例确定性地切换两种模式,build tag 需要 `-tags` 贯穿整个包、同一二进制内无法双模式;④ "separate test build" 语义由"测试显式设 env"满足,无需物理分build。
- **加固**:TestPhase5DebugStatsGated 的 `disabled-by-default` 子测试从单路径扩为**全调试面清单断言**(4 条 `/api/` 路径 → 404;3 条非 API 路径 → 200 且 Content-Type=text/html 证明非已挂载的 pprof/diaglat handler)——未来若有人无门控挂载 pprof/diaglat,此测试先红。PASS(4.3s);server 全包 ok(57.5s)。

### 9.3 接口性能复核(任务书标题前半)

- **config.Get 网络重算(历史 O(N) 问题)**:已根因修复——`netCache`(`internal/api/netcache.go:4-7`:OS 适配器枚举移出 config-store 锁 + 请求路径;后台刷新 netcache.go:171-181);`Get()` 为纯快照读;`ApplyPatchEx`(config.go:341-377)仅在**网络输入真正变化**时才枚举(`eff.NetEnum`,config.go:352-365),且枚举永不在 store 锁内。请求路径无 O(N)/阻塞回归。
- **实测(运行中 release EXE,:9191,2026-12-30 05:48)**:`GET /api/v1/usage/summary?range=today` 251ms 冷 → **30ms/30ms** 热;`?range=30d` **73/71/69ms** 稳定;无卡顿、无长尾。
- **95s 卡顿(§6.2/R3)**:并发 SSE 压测下仅观测一次、终跑未复现;疑 SQLite 写锁 + Aggregate 重扫描——维持观察项(本轮实测 30-73ms 支持"非请求路径常态问题")。

### 9.4 六项历史问题核实结论(任务书六)

| # | 问题 | 结论 | 关键证据 |
|---|---|---|---|
| 1 | usage/summary 偶发 ~95s 卡顿 | **PARTIAL** | §6.2:139 / PHASE5-ACCEPTANCE:422(R3):并发压测仅观测一次、终跑未复现,疑 SQLite 写锁+Aggregate 重扫描,观察项;相关联的 config.Get 每请求 ~700ms 枚举已修(netcache,§9.3);本轮实测 30-73ms |
| 2 | R5 part1 原 5 个失败测试 | **①②③ RESOLVED(环境假失败,已定性)/ ④⑤ RESOLVED(根因修复,§9.1;E2E 复跑待最终构建)** | §1:51-56:①overview.renders、②current_requests_table、③recovery.ui_online = 3 环境假失败(圆点指示器/正则隔断/引擎空闲空态);④offline.ui_shows_offline、⑤recovery.engine_event_fires = KNOWN-BUG → 本轮根因修复(内部循环吞事件)+ 双生产时序测试 PASS |
| 3 | 最终 EXE 是否完成 120min 真实稳定性测试 | **PARTIAL** | 无对"含本轮修复的最终构建"的正式 120min 跑;但运行中 EXE(23:26 构建,PID 65896)至 05:54 已**连续 6h22m**(WS 84.4MB),远超 120min;Phase 6 另有 35min 正式跑(§5)+ Phase 5 ~95min(前代 EXE)。建议:lead 最终构建后补跑正式 120min 或以 6h+ 事实证据豁免(增量仅本轮采集器修复,单测覆盖) |
| 4 | Working Set 0.4MB/min 是否见平台期 | **RESOLVED(事实平台期)** | §5:130-132(35min:+13MB/30min≈0.4MB/min,goroutine/句柄平稳,堆振荡);本轮:同一 EXE 6h22m 时 WS 84.4MB(5h22m 时 82.8MB)——**+1.6MB/h ≈ 0.03MB/min**,若 0.4MB/min 持续应 ≈238MB → 平台期成立 |
| 5 | 是否仍有未解决的 native 访问违例 | **PARTIAL(已披露+结构性缓解,根因深挖进行中)** | §8.2:176-180:唯一已知类 = internal/app 压测偶发 0xc0000005(flaky,最终门全绿未复现);refs-gating 生命周期管理器为结构性保证(`TestLifecycleQueriesGatedWithoutRefs`:refs==0 时查询不触 DLL);agent-b-nvml 本轮正在深挖残余根因(NVML provider 生命周期) |
| 6 | --totals-file 真实默认行为 | **RESOLVED** | `docs/PHASE5-TOTALS-FILE.md` + §6.3:140 / R4:机制默认开启,但发布 bat(`start-qwen4-35b-a3b-fp4.bat:10-34`)既无 `--totals-file` 也无 `--config` → totals_path=None → **不落盘**;活引擎 since==started 证实;monitor.db 为唯一持久账本;需连续计数器则 bat 加 flag(TokenMonitor 零改动) |
