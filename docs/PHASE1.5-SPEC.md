# TokenMonitor Phase 1.5 设计与工程规范(唯一协调依据)

本文件是 Phase 1.5(UI/响应式/交互优化)的规范与边界矩阵。子代理只在自己边界内改文件;
规范冲突时以本文件为准,仍无法裁决的在最终报告中列出交主代理裁决。

硬约束:不重建项目、不删功能、不换技术栈、不接真实 Basalt、不新增一级菜单、
不改无关后端架构。禁止用 `overflow-x:hidden`、全容器 overflow:hidden、整页缩放、
缩小文字到不可读、隐藏核心指标等方式掩盖溢出——必须修真正溢出的元素。

---

## 1. 设计令牌(tokens.css 唯一来源)

浅色(默认):
- 页面背景 `--bg-page: #F6F8FB`;内容面 `--bg-surface: #FFFFFF`;次级面 `--bg-subtle: #EEF1F6`
- 主要文字 `--text-1: #18212F`;次要 `--text-2: #596579`;辅助 `--text-3: #748094`
- 边框 `--border: #E3E8EF`;强边框 `--border-strong: #CBD3DE`
- 主色 `--brand: #2563EB`;hover `#1D4ED8`;soft `rgba(37,99,235,.10)`
- 状态:ok `#157A55` / warn `#A66A11` / danger `#D33F3F`(soft 为 12% 透明底)
- 图表:decode/input `#2563EB`、output `#7C9CF2`(与输入拉开明度差)、prefill `#0E7490`、
  grid `#E8ECF2`、fill-decode `rgba(37,99,235,.08)`

深色 `[data-theme='dark']`:
- `--bg-page: #12151A`;`--bg-surface: #1A1E26`;`--bg-subtle: #232936`
- `--text-1: #ECEFF4`;`--text-2: #A7B0BD`;`--text-3: #7E8794`(对比度较 Phase1 提升)
- `--border: #2A303C`;`--border-strong: #3B4351`
- `--brand: #6B9AF0`;hover `#8AB0F5`;soft `rgba(107,154,240,.16)`
- 状态:ok `#43B085` / warn `#D6A04A` / danger `#E56B6B`
- 图表:decode `#6B9AF0`、output `#9DBBF5`、prefill `#35A8C0`、grid `#272D38`、fill `rgba(107,154,240,.10)`

字号(桌面 → 移动 ≤767px 在 tokens 里用媒体变量或组件内覆盖):
- 导航 14px;页面标题 20px;模块标题 15–16px;正文 13–14px(移动 14px);
- 数据标签 12–13px;关键数字 26–30px(移动 22–26px);表格行高 40–46px
- 数字一律 `font-variant-numeric: tabular-nums`

间距/圆角/阴影:沿用 4px 体系(--sp-*)与现有圆角;阴影保持克制(--shadow-sm/pop)。
触控目标 ≥44px(移动按钮、分段项、列表行)。

单位统一(全应用一致,格式化函数集中在 utils/format.ts):
- Token:千分位整数;≥1e6 允许紧凑 K/M/B 但必须 `title`/点击可见完整数字
- 速度 `tok/s` 1 位小数;显存/内存 `GiB` 1 位小数(禁止 MB 坐标轴,如 25k MB → 25 GiB)
- 频率 `MHz` 整数;温度 `°C` 整数;百分比 `%` 整数;功率 `W` 1 位小数
- 不可得值一律 `—`(em dash),不得伪造数值

## 2. 应用外壳与导航(A 负责,其他代理不得改 App.vue)

- 桌面(≥768px):顶部导航高 56px sticky;左 logo+「TokenMonitor」;中 4 菜单;
  右 引擎状态点+文字、主题循环按钮。内容区 max-width 居中。
- 移动(<768px,useMobile):
  - 顶部紧凑单行栏 48px:左=当前页面名(来自 router meta),右=引擎状态点(仅点,无文字可省略)。
  - 底部固定导航:position:fixed;bottom:0;height:calc(56px + env(safe-area-inset-bottom));
    4 项图标+文字,active=brand;必须适配动态地址栏(用 `100dvh` + safe-area,
    内容区 padding-bottom = 导航高 + 16px + safe-area,保证最后一项不被遮挡)。
  - 顶栏已显示页面名时,内容区不得再出现同名大标题(PageHeader 在移动隐藏 h1,见 §3)。
- 四菜单名统一:**概览 / 用量 / 系统 / 设置**。router meta.title 与 navItems 全部用「概览」,
  清除所有「总览」字样(App.vue、router、各视图、测试、文档字符串)。

## 3. 公共组件契约(components/ui/*,A 创建,B–E 消费)

- `<PageHeader :title :subtitle?>`:桌面渲染 20px 标题+副标题;移动(useMobile)不渲染 h1
  (顶栏已承载),仅在有副标题时渲染 13px 副标题行。视图不得自行渲染移动大标题。
- `<SegmentedControl :options :modelValue @update:modelValue>`:inline-flex、可换行
  (flex-wrap:wrap;gap:4px);移动占满独立一行时子项 flex:1 均分;触控高 ≥44(移动)/28–32(桌面)。
  所有时间范围/指标/明细切换必须用它,禁止裸 nowrap 按钮行。
- `<MetricGrid :cols>`:CSS grid;列数由 props+媒体查询决定(概览:宽 5–6 列 / 中 3 列 / 移动 2 列;
  用量:宽 6 或 3 列 / 移动 2 列);每格 `min-width:0`;**禁止奇数孤行**:格数不被列数整除时
  末行空格补占位或调整 cols 使整除(概览 6 指标=2×3 移动、3×2 中、6 宽;用量 6 指标同理)。
- `<MetricTile :label :value :unit :emphasis?:'hero'|'primary'|'default' :title?>`:
  标签 12–13px text-2;数值 tabular-nums,hero 26–30px/primary 22–26px;单位 12px text-3 与数值
  基线对齐;紧凑数字用 title 提供完整值;值区 `min-width:0` + `overflow-wrap:anywhere` 兜底。
- `<Panel :title? :actions? slot>`:白(深:--bg-surface)内容面,1px --border,圆角 --r-container,
  内边距桌面 16–20px/移动 12–16px;用于主图表区、明细区、设置分组——**不要**给每条数据套卡片。
- `<ProgressBar :label :valueText :percent :tone?>`:细条 4–6px 圆角;label 左、valueText 右同行;
  必须带明确名称(如「利用率」「显存」),禁止无名裸条。
- `<EmptyState :text :icon?>`:居中简洁空状态。
- `<CopyRow :label :value>`:标签+等宽值(可换行 overflow-wrap:anywhere)+复制按钮;
  复制成功/失败 toast;移动端可完整查看并复制长地址。
- `<TrendChart :option :height? :onResize?>`:ECharts 封装;ResizeObserver 监听容器尺寸
  立即 resize;隐藏→显示(v-show/路由切回)时主动 resize;`connectNulls:false`(数据缺口不连线);
  主题切换时重取色重建 option 的 colors 部分;初始化在 nextTick 且容器有非零尺寸后。
- 既有组件(StatusDot/Badge/Section/DataTable/KVTable/FormField/EmptyState/ProgressBar/ToastHost)
  由 A 按新令牌与契约重构;B–E 只消费不修改;确需新原子组件放在自己 `components/<page>/` 下。

## 4. 溢出根因守则(所有代理必须执行)

- 任何 grid 轨道用 `minmax(0, 1fr)` 或给子项 `min-width:0`;flex 子项默认 `min-width:0`。
- 禁止 `width:100vw`;容器宽度一律百分比/max-width:100%。
- 禁止无换行保障的 `white-space:nowrap` 行:分段控件、KPI 行、图例行必须 flex-wrap 或独立成行。
- 长内容(模型名、请求 ID、IPv6、路径):`overflow-wrap:anywhere` + 必要处 ellipsis(白名单 class `.clip`)。
- 图表容器宽度=可用宽度;canvas 实际 CSS 宽度必须等于容器 clientWidth(布局测试会校验)。
- 表格在 <768px 一律转紧凑卡片/列表(保留全部字段,三行式见 §6)。
- 验收以 Playwright 实测 scrollWidth/getBoundingClientRect 为准,不以截图目测为准。

## 5. 概览页(B)

信息结构(桌面):
- 删除标题与模型信息间过大留白(模块间距 16–20px)。
- 模型信息条:模型名称、引擎名+版本、在线状态、运行时长、并发数量、KV 使用——自然换行,
  不挤一行;与 KPI「当前并发」重复时保留 KPI 处一处即可(模型信息条不再显示并发)。
- KPI 六项:今日 Token(hero)、输入 Token、输出 Token、生成吞吐(primary)、请求次数、
  当前并发(`1 / 2` 形式)。列数:宽 6(≥1280)/ 中 3(768–1279)/ 移动 2(<768),全部整除无孤行。
- 实时推理趋势:Panel 包裹;头部桌面=标题左、时间范围+指标切换右;移动两行:
  行1 标题+时间范围,行2 指标切换(生成速度/输入速度/对比);仍不足则指标切换独立一行。
  曲线线宽 1.5–2px、输入/输出/对比色对比度足;主图高度随视口(桌面 260–320px,移动 200–240px);
  刷新不抖动(增量 setOption 不整图重建);缺口不连线。
- 当前请求:只展示 等待中/预填充/生成中;已完成请求不得出现(视图层过滤,不改 store)。
  空闲空状态。请求卡移动三行:行1 ID+状态;行2 输入 Token+已生成 Token;行3 生成速度+运行时间;
  桌面三列平衡布局,避免左空右满。
- 硬件摘要:每块明确命名:`GPU 0 · Tesla V100-PCIE-32GB` 标题 +
  利用率 x% / 显存 a / b GiB / 温度 x°C 三行 ProgressBar(细);GPU1 同理;CPU、内存同样明确标签。
  桌面重平衡:当前请求与硬件摘要左右两栏按内容宽度分配(如 3fr/2fr),避免单侧大面积空白。

## 6. 用量页(C)

- 日期筛选保留:今日/昨日/近7天/近30天/自定义;切换后摘要+图表+明细同步更新。
- 摘要六项:总 Token、输入、输出、缓存命中、请求次数、日均 Token;
  **选择单日时**「日均」替换为「平均每次请求 Token」(总/请求数)。列数:宽 6 或 3、
  768px 禁止 6 列拥挤(用 3)、移动 2×3,整除无孤行。
- Token 趋势图:全部时间桶必须可见(21:00/22:00/23:00 在手机上也要能看到);
  横轴标签可抽稀但柱数据不裁切;输入/输出颜色区分度足;图例与坐标轴可读;
  手机触摸可查看数据(tooltip triggerOn touch);范围变化重算轴;容器变化立即 resize;不被父容器裁切。
- 明细:桌面完整表格(行高 40–46px,列可排序保留);移动紧凑列表(每日统计三行式/请求记录三行式);
  「每日统计/请求记录」切换在宽度不足时独立成行且完整可见;分页器移动适配(按钮 ≥44px、可换行)。
- 长模型名/长 ID/长数字:ellipsis 白名单 + title;数字 tabular-nums。

## 7. 系统页(D)

- 顶部统一时间选择器(5 分钟/15 分钟/1 小时)控制所有硬件趋势图;删除各区块重复选择器。
- GPU 区块标题:`GPU 0 · Tesla V100-PCIE-32GB`。核心信息:GPU 利用率、显存使用量、核心温度、
  核心频率(各一次,禁止同值重复两行);次要:显存总量、显存频率、风扇、实时功率(有数据才显示)。
  不可得=—;**V100 风扇不得模拟**(Go mock 改 fan_percent=nil,契约测试同步)。
- 显存坐标单位 GiB(轴标签如 20 GiB),禁止 MB 轴。
- 图表布局:桌面宽屏(≥1024)左利用率/右显存;中宽与移动(含 768)改上下排列或
  利用率/显存单图切换(SegmentedControl);任何宽度不得隐藏/裁切右侧图表。
- CPU 与内存:桌面宽屏左右并排(缩短页面),移动上下;减少重复说明文字;
  CPU 名称 ellipsis+title;内存总量/已用/可用 GiB。
- 页面底部保留采集时间戳一行(12px text-3)。

## 8. 设置页(E)

- 桌面:内容主体 max-width 960px 居中;统一设置行布局:左=名称+一句说明,右=控件;
  分组:推理引擎/数据采集/网络访问/外观/关于;组间留白+细边框分隔;行间距 ≥16px。
  参考宽度:引擎地址/API Key 320–440px;采集间隔/保留天数/端口 120–160px;开关与选择器自适应。
- 采集间隔以秒为主显示(0.5/1/2/3/5/10 秒预设 SegmentedControl + 自定义输入,范围仍 250–60000ms);
  硬件采集间隔、保留天数(请求/历史)同风格;后端仍存毫秒。
- 保存逻辑统一:普通配置一个统一保存入口(页面底部 sticky 操作条或分组唯一入口,二选一但全页一致);
  未修改时保存按钮禁用;修改后提示「存在未保存内容」;主题切换立即生效(不依赖保存);
  测试连接独立按钮,未实现真实测试前不得显示虚假成功(当前阶段:点击后如实提示「第一阶段未实现」)。
- 网络访问:突出一个推荐 LAN IPv4(从实际网卡+监听地址+默认路由选,不硬编码),CopyRow 展示
  `http://192.168.x.x:PORT`;其他地址折叠为「其他网络地址(N)」展开;分类:本机/局域网 IPv4/
  IPv6/虚拟网卡/VPN,不得无差别标记可访问;IPv6 URL 必须 `http://[addr]:port`(Go 用 net.JoinHostPort);
  生成链接前校验实际监听支持该地址族(不支持则不生成链接只展示地址)。
- 移动:全部纵向;地址/API Key 输入占满宽;数字输入合理占宽;名称与控件间距明确;
  说明文字在设置行内部;保存操作条不得遮挡底部导航(content padding 已含);长地址可完整查看复制。
- 关于:名称/版本/数据目录(CopyRow)。外观:浅色/深色/跟随系统 SegmentedControl,即时生效。

## 9. 边界矩阵(文件级)

- A 公共:frontend/src/styles/*、App.vue、main.ts、router/index.ts、index.html、
  components/*.vue(既有公共)、components/ui/*(新建)、composables/useMobile.ts、
  composables/useChartTheme.ts、styles/chart-defaults.ts、utils/chart-defaults.ts。
- B 概览:views/OverviewView.vue、views/overview/*、components/overview/*(新建)。
- C 用量:views/UsageView.vue、views/usage/*、components/usage/*(新建)。
- D 系统:views/SystemView.vue、views/system/*、components/system/*(新建);
  Go:internal/collector/mock/mock.go(风扇置 nil)及其契约测试。
- E 设置:views/SettingsView.vue、views/settings/*、components/settings/*(新建)、stores/settings.ts;
  Go:internal/config/config.go(地址枚举/分类/JoinHostPort)、对应 api handler 与测试。
- 主代理:docs/PHASE1.5-SPEC.md、styles/tokens.css 与 base.css 的最终调整权、
  Playwright 布局测试(scripts/layout-test/* 或 frontend/tests/*)、集成与终审。
- 通用规则:stores/ 除 E(settings.ts)外不得改;engine.ts 只消费;utils/format.ts 由 A 维护、
  其他代理可调用不可改(需要新格式化函数时在报告提出);禁止改其他代理边界内文件;
  公共样式(tokens/base)只 A 改;深色模式所有新组件必须同时验证。

## 10. 验收门槛(主代理执行,代理自测参考)

- Playwright(系统 Chrome channel)16 视口 × 四页 × 浅/深 + 场景(横屏/长数字/长模型名/双 GPU/
  无请求/双并发/引擎离线):documentElement/body scrollWidth ≤ clientWidth/innerWidth;
  关键元素 rect 不超视口、不被祖先裁切、不重叠;ECharts canvas CSS 宽 == 容器 clientWidth;
  失败输出 页面/视口/选择器/尺寸/父尺寸/溢出像素/截图。
- 移动端每页四张:视口首屏/中部/底部/全页,确认底部导航真实固定。
- go test ./...、vue-tsc、前端构建、浏览器控制台零 error、EXE 重编译与桌面/浏览器/设置/主题/SSE 验收。
- 终审截图 shots/phase1.5/:四页 × 390×844 / 768×1024 / 1440×900 + 390 深色概览 + 1440 深色概览。