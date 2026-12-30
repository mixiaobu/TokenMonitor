# Changelog

本文件记录 TokenMonitor 的所有重要变更。格式参考 Keep a Changelog。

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
