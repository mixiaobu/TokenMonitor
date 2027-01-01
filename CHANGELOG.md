# Changelog

本文件记录 TokenMonitor 的所有重要变更。格式参考 Keep a Changelog。

## [1.0.5] - 2027-01-01

> 产品精修:统计基线乱序安全、托盘零 DB 与聚合性能、全项目格式化统一与精确值交互、四页信息层级重构。

### 新增

- **统计基线乱序安全**:`ApplyChannelADelta` 按 (实例, 采样时刻, 累计值) 三元组判定——乱序旧采样整体忽略(不动基线/不加累计/不记缺口)、时钟回拨应用增量且 `updated_at` 不回退、字段级重置只重基线回退字段(其余增量照常落库);四采样序列与九场景测试钉住(旧时间较大累计、同时间不同累计、重复采样、实例切换、代次、时钟回拨、引擎重启、采集器重建、清理期旧请求)。
- **精确值交互 `ExactValue`**:紧凑数值悬停/聚焦/点击展示千位分隔完整值(body 级浮层、视口边界翻转、深浅主题、Esc/外部点击/滚动关闭);概览/用量/系统全页与表格接入。
- **时间格式三函数**:采集配置(`0.5 秒`/`2 秒`)、请求延迟(`156 ms`/`1.2 s`)、运行时长(`1 天 12 小时`)按场景各自语义;`formatDuration` 删除。
- **已提交统计快照缓存 `TodayCache`**:托盘 tooltip 读取零 DB(实测 100 次刷新 0 查询);统计提交/跨天/清理/热重建/启动/失效六路触发更新,惰性刷新双检锁。
- **聚合状态标记 `aggregates_ok`**:查询失败显式标记,区分 零用量/无记录/查询失败/部分统计/暂不可用;DB 故障保留最后有效值+过期标记,禁止清零已确认历史。

### 变更

- **格式化权威修复**:`formatBytes`/`formatMemFromMB` 基础档丢单位修复(999→`999 B`、518.7→`518.7 MiB`、1023→`1,023 MiB`、1024→`1 GiB`);`formatRequestCount` 接入正式组件;边界表驱动测试 242+ 用例(含超 2^53/null/NaN/Infinity)。
- **存储聚合性能**:`storage.Aggregate` 改 SQL 端求和(10 万条 313.5→106.9 ms/op、101.8→0.13 MB/op);`ReconciliationCoverage` N+1 逐日查询改单次范围扫描。
- **实时新鲜度契约**:requests 事件携带 `sampled_at`(与内容变化无关的采样成功时刻);每路数据按自身采样节奏与间隔判定(请求用请求采集间隔);服务端时钟 offset 校正(无裸跨钟比较);采集间隔热更新后新鲜度同步免重连 SSE。
- **概览页**:模型信息区层级化(引擎名+版本成对、长名换行、元数据对);核心指标六项(宽屏六列/中屏三列/手机两列三行),并发请求移入指标区;部分统计徽标并入标签行;空闲提示去重;显存高占用默认品牌色(非严重告警)。
- **用量页**:摘要六项(输入下挂预填充、缓存复用下挂命中率);删散落预填充行与常驻统计覆盖长句(并入徽标弹层);两表紧凑值+精确值交互、表头/对齐/行高/分页统一;正常日期不加醒目徽标。
- **系统页**:GPU 三层信息层级(核心指标/次要指标/静态详情默认折叠);删传感器不可用推断文案(缺失统一 — + 提示);硬件状态条仅异常态渲染;时间选项统一「5 分钟/15 分钟/1 小时」。
- **设置页**:移除 960px 整体限宽与其余三页同容器同边界;宽屏双列(左 58% 引擎/采集/数据,右 42% 网络/外观/桌面/关于);采集间隔改紧凑下拉(保留自定义与合法范围);删重复辅助说明与重复「未设置」。
- **视觉规范**:tokens.css 统一 `--content-max`/`--page-pad`/`--title-page`/字号族/`--gap-module`/`--pad-card`/`--ctl-h`;四页容器、控件高度、分割线、悬停态走变量;深色次要文字对比度 ≥4.5:1(浅色 `--text-3` 加深至 5.1:1);共享组件收敛变量。
- **窗口生命周期**:destroyed 守卫(窗口销毁后不再调用 runtime/ExecJS);隐藏状态 CAS 化(修复退出并发时「退出被拦截」卡死);windowSession Resume/Shutdown channel panic 路径消除;概览/用量/系统 keep-alive 缓存+校准定时器停复;实时刷新增量更新不整页闪。
- **平均生成速度口径统一**:权威来源 = 持久聚合(usage_hourly Σoutput/Σdecode_ms),与每日表 `avg_decode_tok_s` 同口径;mock 栈同步;request_log 聚合仅单请求展示。

### 修复

- **usage/status 在 real 模式必 panic**:`MockDB: deps.DB.Path()` 缺 nil 守卫(现网每轮询丢一条连接);补守卫+单测。
- **图表 Tooltip 裸浮点**(`98.4170913696289` → `98.41%`);显存轴低于 1024 MiB 裸数 → `N MiB`;百分比系列补 %。
- **同页时间格式混用**(`1d 16h` 与 `5 分钟/15 分钟/1 小时` 并存)→ 按场景统一。
- **cached > prompt 不再静默 clamp**:记 `scope_anomaly` 缺口+当日 completeness partial。
- 用量趋势未来时间不显示伪造 0 Tooltip;实时吞吐空闲 0 实线/未知断线/生成中实值。
- v1.0.4 遗留 WebView2 生命周期隐患(窗口销毁后 ExecJS、托盘退出与隐藏并发)。

### 已知问题

- 沿 v1.0.4:EXE 未签名;summary 偶发 ~95s 卡顿;V100 SM 时钟偶发瞬时 0;go-webview2 渲染进程崩溃时主循环栈 panic(第三方潜在面)。
- 用量趋势未来桶判定取 option 构建时刻(数据更新即重建,影响轻微)。
- `aggregates_ok` 粗粒度:任一权威查询失败即标 false(字段级状态后续再加)。

## [1.0.4] - 2027-01-01

> Windows 系统托盘与后台静默运行:关闭窗口默认收起到托盘,托盘菜单完全退出;支持启动时最小化;Toast 完整显示与四类交互;演示数据库逻辑移出正式路径。

### 新增

- **Windows 原生系统托盘**(`internal/tray`,纯 syscall 零新增依赖):专用消息线程 + Shell_NotifyIconW,单实例图标;单击/双击显示激活主窗口,右键菜单(打开 TokenMonitor / 浏览器打开 / 退出);悬停展示实时快照(模型 / 生成吞吐 / 并发 / 今日用量——2s 轮询内存缓存,零数据库查询,变化才更新);Explorer 重启(TaskbarCreated)自动恢复图标;关机/注销(WM_QUERYENDSESSION)触发退出,不阻止系统关机。
- **桌面行为设置**(设置页新「桌面行为」分组,仅本机桌面端):「关闭窗口时收起到托盘」(默认开)、「启动时最小化到托盘」(默认关);旧配置缺失字段按默认值补齐并幂等写回;远程网页客户端只读且整组隐藏。
- **静默启动**:窗口创建即隐藏(wails StartHidden,无首帧闪烁),HTTP / Basalt 采集 / 硬件采集 / SQLite / SSE / 托盘全部正常初始化,局域网访问不受影响;托盘创建失败自动回退显示主窗口。
- **统一窗口恢复入口**:托盘左键、单实例二次启动激活、调试端点、程序内部激活四路径收敛于 RestoreWindow(最小化恢复 + 显示 + 250ms 置顶闪烁仅此一处)。
- **运行时调试端点**:`GET /api/v1/debug/runtime`(goroutines/堆内存等)、`GET/POST /api/v1/debug/window`(窗口状态查询与 show/hide/toggle 控制,仅回环)——供自动化验证与诊断。
- **Toast 交互增强**:四类(success/info/warning/error);时长 2500/3000/4000/5000ms 基准、长文案按字符延长封顶 10s;相同内容合并重置计时;同屏上限 3 条;桌面悬停暂停、移出续计时;错误与长提示手动关闭;Teleport 挂载 body 脱离父容器层叠影响。

### 变更

- **窗口关闭行为**:默认收起到托盘(设置可关,关闭后 X 按钮完全退出);Alt+F4 与关闭按钮一致;托盘退出为完整幂等退出(停 tooltip 轮询 → 撤托盘图标 → 停采集/NVML → 关 HTTP/SSE → 关数据库 → 释放单实例句柄),无重复 Shutdown、无进程残留。
- **Toast 完整显示**:移除固定高度(40/44px)+ nowrap + ellipsis 裁切;宽度随内容自适应(480px 封顶)、高度由内容撑开、多行自动换行(支持中文/长英文词/URL/Windows 路径/多行错误);移动端 14px 字号、顶部安全区、<360px 边距收敛 12px。
- **z-index 层级规范**:tokens.css 统一 `--z-savebar:20 / --z-popover:30 / --z-nav:50 / --z-overlay:80 / --z-toast:100`;清理弹窗遮罩 100→80,Toast 显式压过弹窗,打开清理弹窗时错误提示可见。
- **演示逻辑清理**:正式路径不再创建/打开/清理 mock.db(`Options.DemoDB` 测试注入保留模拟能力);demo_mode 配置字段、加载归一化与补丁兼容全部保留;用户磁盘已有的 mock.db 不删除、不迁移,全新安装不再产生。
- **单实例激活**:先 ack 后恢复窗口(第二次启动的 EXE 立即退出);窗口恢复/闪烁逻辑单点化,避免连续激活状态错乱。
- **后台资源**:窗口隐藏期间既有 document.hidden 守卫接管(图表 setOption 暂停暂存、每秒时钟停表、REST 刷新跳过、回前台强制校准);SSE 采集与推送不停,局域网手机端持续实时。

### 修复

- **config.json UTF-8 BOM 容忍**:PowerShell 5.1 等工具写入的带 BOM 配置不再被误判「配置损坏 → 回退默认 → 端口冲突消息框阻塞」。
- **v1.0.3 管线测试间歇失败**:假引擎实例锚(totals.since/started)原按请求重算(秒级)→ 通道A 每 tick 都是首观测、聚合永不提交;改为构造时固定(与真实引擎进程内稳定一致),`-count=10` 全过。
- **Toast 移动端过窄**:fixed+left:50% 的 shrink-to-fit 把可用宽压成「视口−left」(改显式 width:100% + max-width 收敛)。

### 已知问题

- 沿 v1.0.3:EXE 未签名(SmartScreen 提示);summary 偶发 ~95s 卡顿;V100 SM 时钟偶发瞬时 0。
- 睡眠恢复/远程桌面断连后托盘图标丢失无系统事件,未做轮询兜底(Explorer 重启场景已覆盖)。
- 托盘菜单退出/系统关机路径由消息线程专项测试覆盖,未做真实注销/关机端到端验证。

## [1.0.3] - 2026-12-31

> 实时数据链路彻底打通与界面精简:概览生成吞吐随实际采样即时更新,空闲时吞吐曲线断线不画 0,用量页六块精简为四块,全局术语统一。

### 新增

- **统一实时推理链路**:throughput 事件扩展 `sampled_at` + `live` 快照(解码/预填充/排队/并发);引擎状态/实时吞吐/活动请求/硬件采样四套独立新鲜度时间戳,各按自身采集频率判定。
- **实时性 DOM 级验收**:t0–t11 模拟序列(225 断言)走「引擎原始→采集器规范化→SSE→Pinia→DOM」全真实路径;60s 单连接证明(无 snapshot/路由/visibility/REST 补偿);真实流量只读对账表(`docs/evidence/v103/`)。
- **用量趋势合并单图**:粒度按范围自动(单日→小时/多日→天),范围统一作用摘要/趋势/每日/请求;Tooltip 含缓存复用/总用量/请求数(TrendPoint 扩展三字段)。

### 变更

- **概览生成吞吐随采样即时更新(P0)**:`onThroughput` 同步写 `store.live` 与采样时间戳;KPI 与曲线最新非 nil 点同 tick 同源;删除 `Smoothed` 双重平滑(引擎 2s 窗口聚合即权威)。
- **吞吐环 gap 规则**:无解码槽位(空闲/仅预填充)时 decode=null → 曲线断线不画 0 不桥接;KPI 的空闲 0/离线 — 与环解耦。
- **多并发修复**:prefill 抑制改按解码槽位计数判定,多并发「生成+预填充」混合时全局吞吐不被清空。
- **状态语义**:在线确认空闲→0+空闲;仅预填充→0+预填充+预填充实际值;离线→—;数据缺失→—(不可得不再伪装空闲)。
- **术语统一**:生成吞吐/预填充吞吐/实时吞吐/活动请求/用量趋势/缓存复用/硬件概况/显存占用率/实时功率等全局唯一名称;图表切换改 生成/预填充/全部。
- **界面精简**:用量页六块→四块(删引擎累计 vs 监控记录、今日小时趋势);设置页删本机接口延迟探测(仅开发诊断);系统页统一顶部时间范围控制;清理弹窗文案用户化;SaveBar 未修改不常驻。
- **概览解耦**:历史统计/实时指标/硬件独立门控,引擎离线不抹掉已持久化今日统计。

### 修复

- 引擎状态没变但采样正常时不再误判数据过期;相同数值连续采样仍推进采样时间。
- 320px 概览摘要/活动请求卡片折行断裂;tooltip 窄屏溢出(confine)。
- 用户可见错误文案改可行动提示(内部错误进日志);「采集模式 真实」「通道A/B」「不可得项以—显示」等开发残留文案清理。
- 构建文档注明 `-tags production`(plain `go build` 弹模态框阻塞主线程,表现为窗口自行退出)。

### 已知问题

- 沿 v1.0.2:EXE 未签名;summary 偶发 ~95s 卡顿;V100 SM 时钟偶发瞬时 0。
- 「未加载 today 时实时吞吐可显示」缺 DOM 级复现(dom-server 快照恒带 today),单测+结构覆盖。

## [1.0.2] - 2026-12-30

> 实时数据链路优化与跨天统计修复:用量页高频事件不再无限推迟刷新,SSE 合并帧不再丢失变化日期,断流尾帧延迟收敛,跨午夜自动切换统计日。

### 新增

- **`server_today` 字段**(`GET /api/v1/health` 与 SSE hello 帧,主机本地时区、与 server_time 同源):统计日唯一权威,跨天自动更新的数据源。
- **SQLite 语句计数钩子**(`internal/storage/querycount.go`:`DB.QueryCount()`/`ResetQueryCount()`,每库独立原子计数,经 `sql.OpenDB` 注入、零调用点侵入):E2E 基准记录真实查询数。
- **`usage_updated` 事件新增 `aggregates_changed`/`from_revision`/`cleanup` 字段**:aggregates_changed 标记本次提交是否改动 daily_usage/usage_hourly(通道A增量与清理 history/all = true,仅明细提交 = false),前端据此跳过聚合刷新——「仅清理请求记录不清空每日汇总」;from_revision 标记本帧覆盖的最小 revision,客户端据此判定真实缺口,合并帧不再以 min/max 伪装连续;cleanup 标记来自清理事务的事件(清理发布点恒 true),前端据此强制重取当前查询。
- **前端纯逻辑原语与测试**:`utils/daybound.ts`(跨天日期纯函数)、`views/usage/refreshMerge.ts`(全量失效三态合并+最大等待调度+单资源在途去重)、`composables/useFreshness.ts`(数据新鲜度判定);vitest 共 92 用例。
- **E2E 专项**(`internal/app/v102_*`、`tests/v102-dom-server`、`scripts/v102-dom-timing.mjs`):15 场景 × 1/3/5 客户端矩阵、高频事件模拟(100/50/10ms)、DOM 更新计时(Playwright)、清理一致性 8 场景。

### 变更

- **跨天自动更新**:预设范围(今日/昨日/近7天/近30天)随 server_today 自动滑动,自定义范围不变;引擎空闲/离线/休眠恢复均正确跨天,不要求切菜单或刷新页面;全应用单一 60s /health 轮询。
- **数据新鲜度判定**:引擎/硬件动态值在超过 3×采集间隔(下限 5s)无新采样时显示不可用,历史累计保留,未受影响子系统继续更新;单次采集失败不翻转。
- **用量页请求去重**:按事件语义选择刷新资源(日期交集/completeness 变化/明细变化),每资源单在途+脏补发;在途慢请求不取消、不重叠、不饿死;保持筛选/分页/排序/滚动。
- **图表绘制节流**:TrendChart setOption ≤500ms(前沿立即+尾部必刷),恢复直显最新不补播动画;use-metric-buffer 增量追加。
- **CI/Release 质量门**:新增可复用 `quality.yml`(typecheck+vitest+build+gofmt+vet+test+race);Release 自带同 SHA 质量门,发布条件显式为 push+tag;vitest 进入 CI 与 Release;本地 build-release/publish 补 vitest。
- **代码质量**:删除 18 个 deprecated 格式化别名与 `tokenText.ts`(零调用方);移除 demoMode 遗留透传;收敛重复的 round1/dateLayout/排序谓词;清理 Agent/Phase 标记与过期注释;main.go/webview2 重复 MessageBoxW 合并。

### 修复

- **用量页高频事件无限推迟刷新**:合并窗口由「每事件重置截止」改为带最大等待合并(首事件定截止、后续只合并内容);10ms 级高频下持续刷新,单事件 ≤250ms 更新,最后一条不丢。
- **`usage_updated` 并发广播乱序**:revision 取号与广播分离时,并发提交可能令客户端先收到高 revision 再收到低 revision,被误判为缺口并触发多余校准;现取号与广播置于同一临界区,revision 顺序即送达顺序。
- **SSE 合并帧丢失变化日期**:合并帧由最新覆盖改为负载合并(affected_dates/changed_buckets 并集、全量失效粘滞、明细标志取或、标量取最新),窗口内被合并变化的日期/桶不再丢失。
- **断流后末帧送达延迟 >800ms**:直通路径先排空旧合并槽(旧槽帧曾后于直通帧送达、revision 落后),尾延迟收敛 ≤300ms。
- **revision 缺口不校准**:客户端收到 revision > 已应用值+1(慢客户端丢帧)时,除应用事件外执行一次完整校准,不再假设中间 revision 已处理。
- **全量失效合并语义**:空 affected_dates(全部日期受影响)在合并窗口内粘滞,后续普通日期事件不降级。
- **引擎部分失败静默**:在线→部分失败且错误签名稳定时不再静默(LastError 纳入事件签名),顶部栏与 last_error 准确反映采集失败。
- **formatThroughput 低于 10000 仅 1 位小数**:改为最多 2 位小数截断(156.789→156.78 tok/s);truncatedDecimalString 整数部分补千位分隔(9999.9→9,999.9)。

### 已知问题

- 缺口校准的 SFC 级接线由浏览器级组件测试覆盖(`scripts/v102-components.mjs` 用例⑦,Playwright);vitest 仍无 jsdom,store 级单独覆盖。
- 卸载后在途请求不主动取消(未引入 AbortController),跑完后由 disposed+seq 双守卫丢弃、不写已卸载组件 ref。
- internal/app 长套件(15 场景矩阵约 815s)以 `TM_V102_FULL=1` opt-in(日常默认 342s);发布工作流传 `full_v102: true` 保持完整验证,CI 以 -timeout 30m/45m 覆盖。

## [1.0.1] - 2026-12-30

### 新增

- **清理数据**(`internal/storage/cleanup*.go` + `internal/api/handlers_cleanup.go` + 设置页「数据管理」):按类型(仅请求记录/历史数据/全部)× 范围(7天/30天/90天/全部时间)清理用量数据;清理前预览删除范围与预计删除数;「清空全部」二次确认,引擎累计基线重基而非清零;仅本机回环客户端可执行。
- **`usage_updated` 实时事件**:统计事务提交后经 SSE 推送(含 revision/受影响日期/今日快照),断线重连以 hello 基线对齐。
- **统一单位格式化**(`frontend/src/utils/format.ts`):Token 用量/上下文容量/吞吐/请求数/内存/功率/频率/百分比/时长语义化函数,紧凑值向下截断去尾零,完整整数千位分隔。
- **vitest**(`frontend/vitest.config.ts` + `src/utils/__tests__/`):格式化函数全示例向量 + 边界测试;`pnpm run test`。

### 变更

- **用量页事件驱动**:`usage_updated` 事件取代 5s 主轮询(60s 低频校准兜底);增量刷新不重置分页/筛选/滚动。
- **设置页精简**:分组收敛为 推理引擎/数据采集/网络访问/外观/数据管理/关于;移除数据来源选择、引擎类型下拉、冗长解释与「立即应用无需重启」类说明;保存成功仅简短反馈。
- **正式版移除演示模式**:始终真实采集;`demo_mode` 配置字段保留兼容,旧配置 `demo_mode=true` 升级后自动归一化回真实模式;mock 采集器与测试保留。
- **README 精简**:压缩至用户视角(功能/截图/使用/构建/说明),移除开发阶段记录与流水线详解。

### 修复

- **页面数据不更新需切页才刷新**(根因修复):SSE 缺少用量事件通道——「今日」统计仅随 snapshot 与首屏 REST 写入,长连接期间永不更新,只有重进页面(重新拉取)才刷新;用量页 5s 轮询在页面隐藏时跳过、回前台才拉取,造成「切一下才更新」的观感。现以 `usage_updated` 事件驱动(事务提交即推送),首屏 REST 增加 revision 守卫防止晚到响应覆盖新事件,请求明细表接入事件刷新触发器。
- **单位换算提前进位**:紧凑值原用 `toFixed(2)` 四舍五入,999999 会显示成 1 M、1755 MHz 会显示成 1.76 GHz;现一律 BigInt 整数商余向下截断(999999→999.99 K、1755 MHz→1.75 GHz),并消除浮点误差(本应 1.15 不会显示 1.14)。

## [1.0.0] - 2026-12-29

> v1.0.0 正式发布。单一版本源 `internal/config/config.go` `Version="1.0.0"`;Windows 版本资源 ProductName=TokenMonitor / FileDescription=「llama.cpp 引擎 Token 用量监控」/ ProductVersion=FileVersion=1.0.0 / OriginalFilename=TokenMonitor.exe。EXE 未代码签名(SmartScreen 可能提示)。

### 新增

- **窗口状态持久化**(`internal/app/windowstate*.go`):记忆窗口宽高/位置/最大化;最小化状态不恢复;显示器断开/分辨率/DPI 变化时修正;降低配置写入频率。关闭即真正退出(无托盘/自启动/保活)。
- **统一数字及单位格式**(`frontend/src/lib/format.ts`):Token 自动换算(0/999/1K/12.35K/1M/8.93M/76.4M/1B,去尾随零,悬停/点击看完整值);紧凑 vs 完整千位分隔;吞吐 tok/s;百分比区分 0% 与不可用「—」;缓存命中率 95.19%;显存/内存 X/X GiB;温度 °C;功率 W;频率 MHz;时间 ms/秒/分秒/时分秒/天;正确处理 null/0/负值/NaN/Infinity/超大数/进位。
- **全局视觉规范**(`docs/design-system.md` + `frontend/src/styles/tokens.css`):蓝色主色、4px 间距体系、系统字体、Tabular Numbers、细分割线;规避 AI 味(彩色卡片堆/蓝紫渐变/大阴影/玻璃拟态/大圆角)。
- **移动端专项**:320×568…768×1024 适配;底部导航固定 + 安全区域 + 不遮挡;表格转列表;图表触摸;日期选择器;输入不溢出;横屏;地址栏;后台恢复。
- **原创应用图标**:蓝色统计图标,多尺寸 ICO(16-256)+ SVG 源;统一 EXE/任务栏/窗口/favicon/品牌标志。
- **发布工程**:`build-release.ps1`(10 步正式发布构建)+ `release\`(TokenMonitor.exe + SHA256SUMS.txt)+ `.gitignore` + `internal/app/upgrade_compat_test.go`(0.1.0→1.0.0 升级路径回归)。
- **设置页精修**:表单宽度/间距/保存按钮/测试连接/未保存状态/失败恢复/校验/手机键盘;移除开发阶段描述;演示模式明确标识;局域网 IPv4 推荐 + 折叠 + 复制 + IPv6;关于 = 名称 + 版本 + 数据目录。

### 变更

- **热更新语义**:Phase 5 起所有设置热生效(端口/监听地址安全重监听,无需重启);清除过时的「修改后需重启」表述。
- **SSE snapshot today 实时化**:概览 `today` 恒为 `hub.Today()` 实时值(2026-12-28),断线/重载不归零。
- **版本统一**:`config.Version` 为单一真源,wails.json / Windows 版本资源 / Go / 前端关于 / README 全部对齐 1.0.0;`about.version` 必随二进制。

### 修复

- **TestScenario26 偶发根因修复**(Phase 5)。
- **SSE 竞态 S1/S2/S3**(Phase 5)。
- **引擎离线/404/非 JSON SSE 静默失效**(bug#1,Phase 5)。
- **概览 today 归零**(Phase 5,2026-12-28)。
- **API Key 掩码**:`MaskAPIKey` 保留前缀 + 后缀(`sk-…abcd`);设置页空输入 = 保持原 Key(`frontend/src/views/settings/draft.ts:182`,有意设计而非 bug——防每次保存误清,后端支持清除)。

### 已知问题(如实披露)

- V100 SM 时钟偶发瞬时 0(驱动层透传,~3/8 概率,TCC 负载下)——`docs/evidence/phase6-review.md` R2。
- `usage/summary` 偶发瞬态 ~95s 卡顿(观测一次未复现,疑 SQLite 写锁 + Aggregate 重扫描)——R3,观察项。
- `--totals-file` 未随发布启用时,引擎计数器随引擎重启归零(TokenMonitor `monitor.db` 为唯一持久明细账本)——R4;需连续计数器请在引擎 bat 加 `--totals-file`。
- 统计限制四条:引擎重启归零 / 引擎前失败盲区 / 环形窗口 / 跨午夜归因——`docs/PHASE3-ACCEPTANCE.md` §12。
- **未代码签名**:发布 EXE 无 Authenticode 签名,首次运行 SmartScreen 可能提示「仍要运行」。

## [0.x] 历史阶段

- Phase 1–1.5:演示模式(mock 采集器)+ 四页面 + SSE 契约。
- Phase 2–3:Basalt 真实采集适配 + 存储 schema(v0.1.0)。
- Phase 3.5:计数模型定稿(channel A/B、COUNTER-MATRIX)+ totals-file 机理研究。
- Phase 4:响应式 + 硬件对账(NVML GPU + gopsutil)+ 性能。
- Phase 5:并发可靠性 / 62min 稳定性 / race / 热更新 / 代码质量(详见 `docs/PHASE5-ACCEPTANCE.md`)。
- Phase 6:最终产品精修 + 发布检查 + v1.0.0(本版本,详见 `docs/PHASE6-ACCEPTANCE.md`)。
