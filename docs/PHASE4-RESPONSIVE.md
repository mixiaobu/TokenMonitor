# Phase 4 响应式布局回归报告(FREEZE §20)

- **执行者**:Agent F(验收)
- **日期**:2026-12-29
- **采用方式**:**真实浏览器捕获为主 + 静态 CSS 分析补充**(两者都用了,分工见下)。
  - 主:通过 ego-browser(bcdp_script + CDP)`Emulation.setDeviceMetricsOverride` 逐档设视口 → SPA 路由切换(`history.pushState` + `popstate`,避开整页导航)→ `Page.captureScreenshot` 落盘 `shots/phase4-responsive/`。截图脚本存档为 `scripts/responsive-regression.js`(经 bcdp_script 执行,提供 `page`/`cdp` 全局)。
  - 补:无法在 real 模式注入的场景(0 卡/4 卡/图表断档/全传感器可用)用源码静态分析论证(文件:行号见 §4)。

## 1. 9 档视口 × 2 页 × 2 主题(36 张,全部实测)

视口:360×800 / 390×844 / 414×896 / 768×1024 / 1024×768 / 1280×800 / 1440×900 / 1920×1080 / 2560×1440;页面:概览(`/overview`)/ 系统(`/system`);主题:亮(`data-theme=light`)/ 暗(`dark`)。文件命名 `NN-{W}x{H}-{page}-{theme}.png`(NN=01–36),机器可读清单 `shots/phase4-responsive/manifest.json`。

**结果(36/36 通过)**:

| 检查项 | 结果 |
|---|---|
| 横向溢出(`documentElement.scrollWidth − innerWidth`) | **全部 36 张 = 0 px**(含 360px 最小档) |
| 导航切换 | <768px(360/390/414)→ 底部 `nav.mobnav`(topnav 隐藏);≥768px → `header.topnav`。36/36 符合(断点实现:App.vue:101/150 `v-if="!isMobile"` / `v-if="isMobile"`) |
| 路由/标题 | 概览=「概览 · TokenMonitor」、系统=「系统 · TokenMonitor」,36/36 一致 |
| 暗色主题 | dataset.theme=dark 全档生效(截图目检无白底残留) |

> 截图清洁度:重拍批次已隐藏 DSH 工具角标(`DIV#ego-agent-cursor-overlay`,fixed+pointer-events:none,非应用 UI);早期 `_probe-390x844.png` 与 `S3-390x844-longname-injected.png` 仍含该角标,判读时忽略即可。

## 2. 断点地图(静态分析,与截图行为互证)

| 文件:行 | 规则 | 档位效果 |
|---|---|---|
| `frontend/src/styles/base.css:267` | ≤1279px | 中屏断点起点 |
| `frontend/src/styles/base.css:274` | ≤767px | 手机断点起点 |
| `MetricGrid.vue:60-74` | `repeat(var(--mg-cols,6),minmax(0,1fr))` → `--mg-cols-md` → `--mg-cols-sm` | 指标网格 6 列 → 3 列(≤1279)→ 2 列(≤767) |
| `OverviewView.vue:70-81` | `minmax(0,3fr) minmax(0,2fr)` → `1fr`(≤767) | 概览双栏 → 手机单栏 |
| `SystemView.vue:140-146` | 1 列 → `repeat(2,minmax(0,1fr))` @min-width:1024 | 系统页 GPU 卡片 1024 起双列 |
| `GpuSection.vue:160-166` | 2 列 → 1 列(≤767) | GPU 详情栅格手机单列 |

关键构造:所有栅格轨用 `minmax(0,1fr)`(0 下限)→ 轨道可收缩到内容宽度以下,**结构性免疫横向溢出**(与 36/36 overflowX=0 互证)。

## 3. 场景实测(注入/交互)

| 场景 | 方法 | 结果 |
|---|---|---|
| **手机横屏**(844×390) | CDP 视口 844×390 + mobile:true,概览/系统各一张(`S1-844x390-{overview,system}-landscape-light.png`) | overflowX=0;宽 844≥768 → 按设计走桌面 topnav(断点以**宽度**为准,横屏即平板宽度,属冻结预期行为而非缺陷) |
| **时间窗切换**(15m→1h) | 1440×900 点击「1 小时」按钮(`S2-1440x900-system-15m-before.png` / `-1h-after.png`) | 切换成功(按钮命中),历史图重渲染无溢出、无残留 |
| **超长 GPU 名称** | 137 字符名称注入 `.gpu-name` 文本(`S3b-390x844-system-gpuname-long-light.png`;另 S3 注入 HistoryPanel 设备选择按钮) | `.gpu-name` 计算样式 = `overflow:hidden; text-overflow:ellipsis; white-space:nowrap` + `title` 存完整值(GpuSection.vue:76 `clip` 类,注释 :121-122 明示冻结 §20 场景);HwStatusBar.vue:37 同 `clip`+title;注入后 overflowX=**0**,名称单行截断+省略号 ✓ |
| **256GB 内存** | 真机即 255.66 GiB(2×Xeon 8168 平台) | 36 张截图的内存面板全部以 261801.5 MiB / ≈255.7 GB 口径正常渲染,无溢出无截断 ✓(对账 §3 亦证数值精确) |
| **不支持传感器** | 真机即 V100(TCC,风扇 null)+ T400(功率 null) | 36 张截图可见"—"占位 + 注记「TCC 模式无风扇传感器」(ProgressBar.vue:99 `percent===null → "—"`;MetricTile note)✓ 未补 0 |

## 4. 无法注入场景的静态论证(real 模式硬件固定:2 卡/传感器组合固定)

| 场景 | 静态证据 | 论证 |
|---|---|---|
| **0 卡** | SystemView.vue:106 `v-if="system.gpus.length===0"` → `.gpu-empty` 空态(:167 样式);HardwareSummary.vue:152「未检测到 GPU」;HistoryPanel.vue:160-161「暂无 GPU 设备,无法绘制 GPU 历史(可切换 CPU/内存指标)」 | 三处均有显式空态分支,栅格无内容时不渲染卡片 → 无溢出路径 |
| **4 卡** | SystemView.vue:140-146(≥1024 双列)+ GpuSection.vue:160-166(≤767 单列)+ 全部轨道 `minmax(0,1fr)` | 4 卡 = ≥1024 下 2×2 栅格、<1024 单列堆叠;minmax(0,·) 无 min-content 下限 → 卡内长文本/图表收缩不溢出(与 2 卡实测行为同构) |
| **图表断档**(历史 null) | TrendChart.vue:53-57:线系列未显式设置时**强制 `connectNulls:false`**;HistoryPanel.vue:7 注释「NULL=断档 → 缺口断线」;ThroughputSection.vue:6「双保险」 | 断档渲染为断线而非连线/补 0,布局层无高度/宽度副作用 |
| **全传感器可用** | 真机受硬件限制无法凑齐(V100 恒无风扇);null→"—" 路径已被 TCC 风扇/T400 功率真实覆盖(§3) | 有值路径即 36 张截图的常态渲染,已覆盖;缺的只是"同一卡全有值"组合,布局行为与单字段有值同构 |

## 5. 局限(诚实声明)

1. 0 卡 / 4 卡 / 断档 / 全传感器为**静态论证**,未获截图(需要 mock provider 或 demo 数据路径;real 模式硬件固定)。
2. 未做真机触摸设备测试(mobile:true 仅改 UA/视口元数据,无真实触控事件);mobnav 点击可达性未逐档点验(结构存在性已验)。
3. ego-browser 对本页整页导航(`Page.navigate`)曾致子进程崩溃,故路由切换用 pushState+popstate;不影响布局结论,但**未经过真实刷新路径**(Wails 打包内刷新行为由 lead 的 wails build 验收覆盖)。
4. DSH 角标在早期 2 张截图中可见(工具覆盖层,非应用 UI)。

## 6. 结论

**9 档视口 × 概览/系统 × 亮/暗 = 36/36 通过**(零横向溢出、导航断点正确、主题正确);**5 个可注入场景全部通过**(横屏/时间窗/超长名称/256GB/传感器缺失);**4 个不可注入场景静态论证通过**(空态分支与 minmax(0,·) 构造)。响应式回归判定:**PASS**。