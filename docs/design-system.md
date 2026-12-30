# 设计系统(唯一权威;Phase 6 已与代码调和)

> 气质:**专业监控软件**。克制、对齐、留白、细分割线。
> 明确禁止:蓝紫渐变、霓虹、玻璃拟态、卡片堆砌、每块数据套圆角卡、图标全放彩色方块、装饰图标、Emoji、巨大标题、营销文案、状态标签满页、过大圆角阴影、环形仪表盘、机械四宫格、过度动画、凑数内容。
> 所有颜色/间距/字号**只允许**引用 CSS 变量(本文档定义),禁止硬编码色值。
>
> **单一来源约定(Phase 6 调和)**:设计令牌的唯一权威是 `frontend/src/styles/tokens.css`
>(Phase 1.5 起);本文档 §1 为其镜像,若两者冲突以 tokens.css 为准并同步修订本文档。
> 组件契约以 Phase 1.5 规范(`docs/PHASE1.5-SPEC.md` §3)与 `frontend/src/components/`
> 实际实现为准;本文档 §3 中与之冲突处已按实现修订。

## 1. 设计令牌(`frontend/src/styles/tokens.css`)

### 1.1 浅色(`:root`,默认)
```css
:root {
  /* 色彩 */
  --bg-page: #F6F8FB;        /* 页面背景 */
  --bg-surface: #FFFFFF;     /* 内容面 */
  --bg-subtle: #EEF1F6;      /* 表格悬停/次级面 */
  --text-1: #18212F;         /* 主文字 */
  --text-2: #596579;         /* 次文字 */
  --text-3: #748094;         /* 辅助文字/轴标签 */
  --border: #E3E8EF;         /* 边框/分割线 */
  --border-strong: #CBD3DE;  /* 输入框悬停 */
  --brand: #2563EB;          /* 品牌/主操作/输入色 */
  --brand-hover: #1D4ED8;
  --brand-soft: rgba(37, 99, 235, 0.10);   /* 选中态底 */
  --ok: #157A55;
  --ok-soft: rgba(21, 122, 85, 0.12);
  --warn: #A66A11;
  --warn-soft: rgba(166, 106, 17, 0.12);
  --danger: #D33F3F;
  --danger-soft: rgba(211, 63, 63, 0.12);
  /* 图表 */
  --chart-decode: #2563EB;   /* 生成速度 */
  --chart-prefill: #0E7490;  /* 输入处理速度(青,与蓝可区分) */
  --chart-input: #2563EB;    /* 用量-输入 */
  --chart-output: #7C9CF2;   /* 用量-输出(与输入拉开明度差) */
  --chart-grid: #E8ECF2;
  --chart-fill-decode: rgba(37, 99, 235, 0.08);
  /* 字体 */
  --font-ui: "Segoe UI Variable Display", "Segoe UI", "Microsoft YaHei UI", system-ui, -apple-system, sans-serif;
  --font-mono: "Cascadia Mono", "Consolas", "Courier New", monospace;
  /* 字号 */
  --fs-nav: 14px; --fs-title: 20px; --fs-section: 15px; --fs-body: 13.5px;
  --fs-aux: 12px; --fs-hero: 28px; --fs-primary: 24px; --fs-data: 17px;
  /* 间距(4px 体系) */
  --sp-1: 4px; --sp-2: 8px; --sp-3: 12px; --sp-4: 16px; --sp-5: 20px;
  --sp-6: 24px; --sp-8: 32px; --sp-10: 40px;
  /* 圆角 */
  --r-input: 6px; --r-btn: 8px; --r-container: 10px; --r-badge: 4px;
  /* 阴影(极克制) */
  --shadow-sm: 0 1px 2px rgba(24, 33, 47, 0.05);
  --shadow-pop: 0 4px 16px rgba(24, 33, 47, 0.10);   /* 仅下拉/弹层/tooltip */
  /* 布局 */
  --nav-h: 56px; --content-max: 1480px; --page-pad: 32px;
  --mobnav-h: 56px;
  --touch-min: 44px;   /* 触控目标下限 */
}

/* 移动端(≤767px):正文字号提升、关键数字收敛 */
@media (max-width: 767px) {
  :root {
    --fs-body: 14px;
    --fs-hero: 24px;
    --fs-primary: 22px;
  }
}
```

### 1.2 深色(`[data-theme="dark"]`,独立调校,非简单反转)
```css
[data-theme='dark'] {
  --bg-page: #12151A;
  --bg-surface: #1A1E26;
  --bg-subtle: #232936;
  --text-1: #ECEFF4;
  --text-2: #A7B0BD;
  --text-3: #7E8794; /* 对比度较 Phase 1 提升 */
  --border: #2A303C;
  --border-strong: #3B4351;
  --brand: #6B9AF0;
  --brand-hover: #8AB0F5;
  --brand-soft: rgba(107, 154, 240, 0.16);
  --ok: #43B085;
  --ok-soft: rgba(67, 176, 133, 0.16);
  --warn: #D6A04A;
  --warn-soft: rgba(214, 160, 74, 0.16);
  --danger: #E56B6B;
  --danger-soft: rgba(229, 107, 107, 0.14);
  --chart-decode: #6B9AF0;
  --chart-prefill: #35A8C0;
  --chart-input: #6B9AF0;
  --chart-output: #9DBBF5;
  --chart-grid: #272D38;
  --chart-fill-decode: rgba(107, 154, 240, 0.10);
  --shadow-sm: 0 1px 2px rgba(0, 0, 0, 0.3);
  --shadow-pop: 0 4px 16px rgba(0, 0, 0, 0.45);
}
```
主题切换:`<html data-theme="light|dark">`;`system` 模式跟随 `prefers-color-scheme` 并在变化时即时切换。ECharts 颜色从 CSS 变量读取(主题切换时重建 option)。
防 FOUC:`utils/theme.ts applyTheme()` 将模式写入 `localStorage['tm-theme']`,`index.html` 内联脚本在首帧前据此(及 `prefers-color-scheme`)预设 `data-theme`。

### 1.3 数字与字体规则
- 所有数字:`font-variant-numeric: tabular-nums`;表格数字列右对齐。
- 大数字(hero)用 `--fs-hero`(28px)weight 600;次级关键数字用 `--fs-primary`(24px);普通数据 `--fs-data`(17px)weight 500;单位用 `--fs-aux` text-3,与数字间 4px。
- 千分位:表格与摘要数字用 `toLocaleString('zh-CN')`(例 1,286,492);图表 Y 轴用紧凑单位(k/M)。
- 禁止斜体;字重只用 400/500/600。

## 2. 布局

### 2.1 桌面(≥1024px)
- 顶部导航 `--nav-h: 56px`,`background: var(--bg-surface)`,`border-bottom: 1px solid var(--border)`,**position: sticky; top: 0; z-index: 50**。
  - 左:原创简洁 Logo(内联 SVG:几何「T」形/柱状 token 意象,单色 brand)+ 产品名「TokenMonitor」(15px, weight 600)。
  - 中:四菜单「概览 用量 系统 设置」(14px)。当前项:`color: var(--brand); font-weight: 600` + 底部 2px brand 细线(菜单项内,非全导航底边)。其余 `color: var(--text-2)`,悬停 `var(--text-1)`。
  - 右:引擎连接状态(StatusDot + 「引擎在线/离线」12px text-2)+ 主题切换(图标按钮,线性 16px;循环 浅色→深色→跟随系统,图标 Sun/Moon/Monitor,title 提示当前模式)。
- 主内容:`max-width: var(--content-max); margin: 0 auto; padding: var(--sp-6) var(--page-pad) var(--sp-10)`;`--page-pad` 在 <1280px 用 24px(base.css 断点规则)。
- 页面结构:PageHeader(页标题 `--fs-title` 20px/600 + 可选右侧操作)→ 若干 Section(周期间距 `--sp-6`,分区之间 1px `var(--border)` 细线或纯间距,**不用卡片包每块数据**)。
- Section:`--fs-section`(15px/600 text-1)标题行;标题右侧可放操作(切换/筛选);内容区顶部与标题间距 `--sp-3`。

### 2.2 移动(<768px)
- 隐藏顶部导航菜单,保留简化顶栏(页名 + 引擎状态点),高度 48px。
- **底部固定导航** `--mobnav-h: 56px` + `padding-bottom: env(safe-area-inset-bottom)`:`background: var(--bg-surface); border-top: 1px solid var(--border)`;4 项:Lucide 线性图标 22px + 文字 11px;当前项 brand 色,其余 text-3;触控区 ≥44px。
- 内容 `padding: var(--sp-4) var(--sp-4) calc(var(--mobnav-h) + var(--sp-8) + env(safe-area-inset-bottom))`;单列;`--page-pad` 不适用。
- 视口高度用 `100dvh`(回退 `100vh`);处理移动浏览器动态视口。
- 表格 → 列表卡片式(行内两列 KV);图表减少横轴标签(隔项显示);日期选择器不超出屏(用原生 `<input type="date">` 或弹层内嵌,宽度 100%)。
- 横屏(≥768px 宽)恢复桌面布局。

### 2.3 断点
`<768` 移动;`768–1023` 平板(桌面布局压缩,page-pad 24);`≥1024` 桌面;`≥1440` 全宽限 1480。

## 3. 组件规格(C/D/E 按此调用;B 实现)

所有组件路径 `@/components/X.vue`。props 接口即 TS 契约,**不得偏离**。

### PageHeader
```ts
props: { title: string; subtitle?: string }
slots: default(右侧操作区)
```
渲染:`--fs-title` 标题;subtitle 12px text-3(标题下 4px);操作区右对齐,间距 `--sp-2`。

### Section
```ts
props: { title: string; hint?: string; divider?: boolean /* 默认 false */ }
slots: default; actions(标题行右侧)
```
标题行:flex,标题 `--fs-section`/600,hint 12px text-3 左侧间距 8px;`divider=true` 时分区上方 1px border + 上间距 `--sp-6`。内容默认上间距 `--sp-3`。

### StatLine(关键数字)
```ts
props: { label: string; value: string; unit?: string; tone?: 'default'|'ok'|'warn'|'danger'; sub?: string }
```
label 12px text-3;value `--fs-hero`/600 tabular(text-1,tone 可换色);unit 12px text-3;sub 11px text-3(趋势/说明,可选)。

### KVRow / KVTable
```ts
// KVRow
props: { label: string; value: string; tone?: 'default'|'ok'|'warn'|'danger'|'muted' }
// 渲染:label 13px text-2(固定宽 120px 桌面),value 13.5px text-1 tabular;行高 32px;tone=muted 时 value 显示「—」
// KVTable:rows: {label,value,tone?}[];细分隔线(仅行底 border)
```

### StatusDot
```ts
props: { state: 'online'|'offline'|'warn'|'idle'; label?: string }
```
8px 圆点(online=ok,offline=danger,warn=warn,idle=text-3)+ 可选 12px 标签(text-2)。禁止发光/动画(离线可 2s 呼吸动画,幅度≤透明度)。

### ProgressBar
```ts
props: { value: number | null; max?: number /*100*/; tone?: 'auto'|'brand'|'ok'|'warn'|'danger'; label?: string; width?: string }
```
高 4px,圆角 2px,底 `var(--bg-subtle)`,填充 tone(value>85 danger,>70 warn,否则 brand/auto=brand);`value=null` → 底条 + 「—」;右侧可选 12px tabular 百分比。

### TrendChart(唯一图表封装)
```ts
props: {
  option: Record<string, any>;        // 完整 ECharts option(颜色变量由内部注入)
  height?: string;                    // 默认 '280px'
  loading?: boolean;
}
```
内部:`echarts/core` 按需(LineChart, BarChart, GridComponent, TooltipComponent, LegendComponent, MarkLineComponent 由 B 注册);`renderer: 'canvas'`;option 变化 → `setOption(option, {notMerge: false, lazyUpdate: true})` **增量更新**;`animation: false`(全局,组件内强制);resize 监听(组件卸载/dispose);主题切换时父级重传 option(B 提供 `useChartTheme()` composable 返回当前色板)。
图表默认值工具位于 `frontend/src/utils/chart-defaults.ts`:`baseLineOption()` / `baseBarOption()` / `readChartColors()` / `lineSeriesDefaults()` 等(`frontend/src/styles/chart-defaults.ts` 为等价 re-export),各视图基于它们改 series。

### DataTable
```ts
props: {
  columns: { key: string; title: string; align?: 'left'|'right'; width?: string; numeric?: boolean }[];
  rows: Record<string, any>[];
  loading?: boolean;
  empty?: string;                     // 默认「暂无数据」
  rowKey?: string;
}
emits: { sort(key: string): void; }
slots: cell-{key}(可选自定义单元格)
```
表头 12px/500 text-3,行高 40px,行底 1px border;悬停 `var(--bg-subtle)`;numeric 列右对齐 tabular;可排序列表头显示 12px 箭头(text-3);空态:居中 text-3 13px,高 120px;加载:细进度条替换表头下边框。**禁止**斑马纹/大圆角/阴影。移动端:页面自行用 `useMobile()` 转列表(组件不处理)。

### Badge
```ts
props: { tone: 'neutral'|'brand'|'ok'|'warn'|'danger'|'demo'; text: string }
```
高 20px,圆角 `--r-badge`,padding 0 6px,11px/500;neutral=bg-subtle/text-2;demo=brand-soft/brand(「演示数据」专用);禁止边框堆叠。

### FormField
```ts
props: { label: string; hint?: string; error?: string; required?: boolean; labelWidth?: string }
slots: default(控件);
```
桌面:label 左列(13px text-2,右对齐,宽 labelWidth 默认 132px)+ 控件右列;hint 12px text-3 控件下 4px;error 12px danger 替换 hint;required 时 label 后 †(brand 色,非红星轰炸——用 12px「*」即可)。移动:label 上置。

### 按钮(全局类,非组件)
`.btn` `.btn-primary` `.btn-secondary` `.btn-ghost` `.btn-danger`:高 34px,圆角 `--r-btn`,padding 0 14px,13px/500;primary=brand 底白字(hover brand-hover);secondary=surface 底 border text-1;ghost=透明 text-2(hover bg-subtle);danger=danger-soft 底 danger 字。disabled:opacity .45 + cursor not-allowed。触控目标移动 ≥40px。

### 输入(全局类)
`.input` `.select`:高 34px,圆角 `--r-input`,border 1px var(--border),bg surface,text-1 13.5px;focus:border brand + `box-shadow: 0 0 0 2px var(--brand-soft)`;error 态 border danger;placeholder text-3。`.input-mono` 用于 URL/key。

### 分段切换(全局类 `.segmented`)
容器:inline-flex,bg `var(--bg-subtle)`,圆角 `--r-btn`,padding 2px;项:高 28px,padding 0 12px,12.5px/500 text-2,圆角 6px;选中:surface 底 + shadow-sm + text-1。**用于**:图表窗口切换、指标切换、用量范围、每日/请求切换、主题。

### Toast(全局)
`frontend/src/components/ToastHost.vue` + `useToast()` composable:`toast.success(msg)` / `toast.error(msg)`;顶部居中弹出,bg surface,border,shadow-pop,13px,高 40px,2.6s 自动消失;成功左侧 3px ok 条,失败 danger 条。**禁止** alert()。

### 空态/离线态
统一组件 `EmptyState.vue`(Phase 1.5 契约,`components/ui/EmptyState.vue` 为透明重导出别名):
`props: { text?: string; title?: string /* legacy:text 别名,text 优先 */; hint?: string; icon?: 'inbox'|'wifi-off'|'database'|'info'|Component /* 默认 inbox */ }`;
线性图标 28px text-3,标题 14px text-2,提示 12px text-3;高 160px 居中。引擎离线时概览请求列表用此组件(「引擎离线,无请求数据」)。

## 4. 图表规范(ECharts)

- 折线:宽 1.5,无符号点,`smooth: false`(监控工具用直折线),`connectNulls: false`(缺口留白);主序列可加 `areaStyle` 用 `--chart-fill-decode`(渐变 opacity ≤0.08)。
- 柱状(用量堆叠):柱宽 ≤60%,堆叠两层(input 深/output 浅),圆角仅顶部 2px;柱间距充足。
- 网格:仅 Y 轴 splitLine(1px `--chart-grid`,实线);X 轴无网格;轴标签 11px text-3;Y 轴紧凑单位(1.2k/3.4M);X 轴时间标签 `HH:mm`(hour)/`MM-DD`(day),密集时隔项显示。
- tooltip:`trigger: 'axis'`,bg surface,border 1px border,shadow-pop,圆角 `--r-input`,12px;数字 tabular;系列前 8px 色点。
- legend:仅多图系列时显示,顶部右侧,11px text-2,图标 10px 圆点。
- **动画全局关闭**(option.animation=false,组件内强制);窗口/指标切换不重播入场。
- 空闲:显示零吞吐直线(y=0 基线)+ 图表上方小字「当前空闲」;数据不可用(null)画缺口。
- 图表容器高度:概览主图 280px;系统页历史图 180px;用量趋势 300px。

## 5. 页面结构规格

### 概览(OverviewView)
1. **引擎状态行**(单行,高 44px,底部 1px border):StatusDot(online)+ 模型名(16px/600)+ 「·」分隔 + 引擎名/版本(13px text-2)+ 运行时长(13px text-2,「运行 33h 51m」)+ 并发(13px text-2,「并发 1/2」);右侧:KV 容量(12px text-3,「KV 46,319 / 1,048,576」)。离线:StatusDot offline +「引擎离线」danger + last_error(text-3 12px)+ 自 offline_since 的离线时长。
2. **关键数据摘要**(横向五列,列间 1px 竖细分割线,padding 16px 0):今日 Token 总量 / 输入 / 输出 / 当前生成速度 / 今日请求数。每列:StatLine(label 12px text-3 上,数字 28px/600,单位)。当前生成速度 tone:生成中 ok,空闲 default(显示「—」或 0?规范:空闲显示 0.0,副标「空闲」)。移动端:2 列网格(总量/请求数各占整行?规范:移动 2×2+1,最后一列占满)。
3. **实时推理趋势**(Section):标题「实时推理趋势」;actions:分段切换[5 分钟|15 分钟|1 小时]+ 分段切换[生成速度|输入速度|对比];TrendChart 280px;对比模式双 Y 轴(左 decode 蓝,右 prefill 青,轴标签同色)。空闲:基线零线 + 「当前空闲」;断线:缺口。
4. **双列区**(grid:1.6fr 1fr,gap 24px;移动单列):
   - 左 Section「当前请求」:DataTable(列:请求 ID/阶段/输入/已生成/速度/已运行);阶段用文字+状态点(Badge 克制:仅阶段列用 8px 点+文字,不用彩色 Badge);空态 EmptyState;移动转列表(每请求:ID+阶段点,下两行 KV)。
   - 右 Section「硬件摘要」:KVTable 风格——每 GPU:名称行(13px/600)+ 利用率 ProgressBar + 显存 ProgressBar(「24.1 / 32 GB」)+ 温度(12px text-3);GPU 间 1px 分割;CPU 行(名称截断 tooltip/核心线程/利用率条);内存行(已用/总 + 利用率条)。null → 「—」。

### 用量(UsageView)
1. PageHeader「用量」+ 右侧 Badge「演示数据」。
2. 范围行:分段切换[今日|昨日|近 7 天|近 30 天|自定义];选「自定义」显示两个 `<input type="date">`(from/to)+「应用」按钮(校验 from≤to、跨度≤366 天,错误 toast)。
3. 摘要条(横向六列细分割线,同概览摘要样式):总 Token / 输入 / 输出 / 缓存命中 / 请求次数 / 日均。
4. 趋势(Section「Token 趋势」+ 粒度说明文字「按小时/按天」):堆叠柱状图 300px。
5. 明细(Section):actions 分段切换[每日统计|请求记录];
   - 每日统计:DataTable(日期/输入/输出/总 Token/请求数/平均生成速度),排序+分页(page_size 14),日期范围筛选(继承范围或自定义)。
   - 请求记录:DataTable(时间/模型/输入/输出/缓存/速度/耗时/状态),分页(page_size 20);移动转列表(时间+状态,展开次要 KV——用 `<details>` 或行内展开按钮)。
   - 数字与摘要/图表一致性由后端保证,前端不加工。

### 系统(SystemView)
1. PageHeader「系统」+ Badge「演示数据」。
2. 每 GPU 一个 Section:标题「GPU 0 · Tesla V100-PCIE-32GB」;参数网格(桌面 6 列 KV 网格:利用率/显存已用/显存总量/显存率/核心温度/核心频率/显存频率/风扇/功耗——**网格不是卡片**,列间细分割线可选);双图表并排(利用率% 折线 180px | 显存 MB 折线 180px,窗口分段[5m|15m|1h]);风扇 null → 「—」+ 注「不可用」。
3. CPU Section:名称/核心/线程/使用率(ProgressBar)+ 使用率趋势图(180px)。
4. 内存 Section:总/已用/可用/使用率(ProgressBar)+ 趋势图(180px)。
5. 采集时间:页脚小字「硬件数据采集于 HH:mm:ss」(text-3 11px)。

### 设置(SettingsView)
1. PageHeader「设置」。
2. Section「推理引擎」:类型(只读 select「Basalt」+ 注「第一阶段仅支持 Basalt」);地址(.input-mono,默认 http://127.0.0.1:9091,校验 URL);API Key(.input-mono type=password,placeholder「未设置」,显示掩码状态);「测试连接」按钮 → toast/内联结果区显示 TestResult.message(**必须含「真实采集未接入」**);「保存」按钮(热更新提示)。
3. Section「数据采集」:引擎采集间隔(数字输入,250–60000ms,默认 1000)/硬件采集间隔(默认 2000)/请求记录保留天数(1–3650,默认 30)/历史统计保留天数(默认 366);说明文字「间隔与保留策略保存后立即生效」。
4. Section「网络访问」:启用局域网访问(switch 样式 checkbox);端口(1024–65535,默认 9191);监听地址(select:所有网卡 0.0.0.0/仅本机 127.0.0.1/具体网卡列表——来自 settings.network.interfaces,标注「物理/虚拟」);本机地址+局域网地址列表(每行 .input-mono 只读 + 复制按钮 → toast「已复制」);注「修改端口/监听地址需重启应用生效」(restart_required 提示)。**远程访问提示**:若当前客户端非回环(前端无法直接判断——由 PUT 403 反馈),PUT 返回 403 时 toast「服务器限制:仅本机可修改设置」。
5. Section「外观」:分段切换[浅色|深色|跟随系统],**立即生效**(写 settings + 应用主题,无需保存按钮)。
6. Section「关于」:名称 TokenMonitor / 版本 1.0.0(随二进制 Version 常量)/ 数据目录(只读 .input-mono + 复制)。
7. 保存反馈:成功 toast「设置已保存」;需重启项在保存后额外提示;校验失败内联 error + toast。

## 6. 动效与性能

- 页面/组件入场:无动画或 ≤150ms opacity;禁止位移/缩放入场。
- 图表:animation false;数据更新不重播。
- 状态点离线呼吸:2s opacity 0.4↔1,仅离线态。
- 主题切换:即时,无过渡动画(或 ≤100ms)。
- 页面隐藏:`document.hidden` 时暂停图表 setOption( stores 累积,恢复时一次性刷新);SSE 连接保持。
- 列表渲染:请求列表 ≤50 条(服务端截断);历史表格分页;禁止虚拟滚动(第一阶段量小)。

## 7. 可访问性与质量

- 对比度:正文 ≥4.5:1,大数字 ≥3:1;状态色仅作辅助(配文字)。
- 触控目标:移动 ≥44px(导航/按钮/开关)。
- 焦点可见:`:focus-visible` 2px brand outline offset 2px(全部交互元素)。
- 图标:仅 Lucide 线性(inbox/activity/cpu/memory/settings/sun/moon/wifi-off/copy/check 等),1.75px 描边,禁止彩色方块底。
- 控制台零错误/零警告(生产构建);无重复 SSE;路由切换 dispose 图表与监听。

## 8. 视觉审查清单(主代理验收用)

横向溢出/文字遮挡/数字截断/图表轴标签重叠/表格超屏/移动导航遮挡内容/深色对比度/间距与字体一致/滚动与缩放/控制台错误/重复 SSE/布局跳动/演示数据标记可见/空态与离线态正确/「—」替代 null。
