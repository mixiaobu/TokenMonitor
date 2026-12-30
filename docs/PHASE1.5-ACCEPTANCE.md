# TokenMonitor Phase 1.5 验收报告

**结论:验收通过 —— 全部门槛通过,布局矩阵 640/640 全绿,控制台零错误。**
**交付物:`TokenMonitor/build/bin/TokenMonitor.exe`(v0.1.0,demo 模式,http://127.0.0.1:9191)**
**验收日期:2026-12-28**

---

## 1. 交付物

| 项 | 值 |
|---|---|
| 可执行文件 | `TokenMonitor/build/bin/TokenMonitor.exe`(Wails v2 单文件,~17.9 MB) |
| 版本 | TokenMonitor v0.1.0 |
| 运行模式 | `demo_mode = true`(内置 mock 数据源,**不接真实 Basalt**) |
| 访问地址 | `http://127.0.0.1:9191`(LAN 已启用,bind `0.0.0.0:9191`) |
| 页面 | 概览 / 用量 / 系统 / 设置(4 个一级菜单) |
| 主题 | 浅色 / 深色 / 跟随系统(即时生效) |
| 数据目录 | `%APPDATA%\TokenMonitor` |

启动方式:双击 `TokenMonitor.exe` → 自动打开桌面窗口并监听 9191;同机或局域网浏览器均可访问。
demo 模式下自动生成 mock 数据(引擎 Basalt / 模型 Qwen4-35B-A3B、今日 Token、请求记录、硬件指标),无需真实引擎。

---

## 2. 验收门槛结果(对照 `docs/PHASE1.5-SPEC.md` §10)

### 2.1 布局矩阵(Playwright 实测)—— ✅ 640 / 640 通过
- **覆盖**:16 视口(320×568、360×800、375×812、390×844、393×852、412×915、430×932、500×900、600×900、768×1024、820×1180、1024×768、1280×720、1366×768、1440×900、1920×1080)× 4 页 × 浅/深 × 场景。
  - 概览 / 用量 / 系统:各 6 场景(默认 / 长数字 / 长模型名 / 无请求 / 双并发 / 引擎离线)。
  - 设置:默认 + 长模型名。
  - 合计 16 ×(3×6 + 1×2)× 2 = **640** 例。
- **校验项**:`documentElement`/`body` 的 `scrollWidth ≤ clientWidth/innerWidth`(无横向溢出);关键元素 rect 不超视口、不被祖先裁切、不重叠;ECharts canvas CSS 宽 == 容器 `clientWidth`;移动端底部导航固定且不遮末项;交互元素不与导航重叠。
- **结果**:`total=640 passed=640 failed=0`,`notRun` 为空(引擎离线场景正常执行)。
- **同时确认**:浏览器控制台**零 error**(640 例 0 console error / pageerror);主题应用成功(浅/深令牌每例生效)。
- 机器报告:`shots/layout-report.json`;失败截图目录 `shots/layout-failures/`(本次 run3 为空)。run1/run2 的 31 张陈旧失败截图(已修复缺陷的历史证据)归档于 `shots/layout-failures-archive-run1-run2/`。

### 2.2 `go test ./...` —— ✅ 通过
5 个测试包全部通过:`internal/api`、`internal/collector/mock`、`internal/config`、`internal/server`、`internal/storage`。

### 2.3 `vue-tsc --noEmit` —— ✅ 通过(exit 0,无类型错误)

### 2.4 前端构建 —— ✅ `vite build` 产出 `frontend/dist`(构建脚本 `vue-tsc --noEmit && vite build` 含类型门槛)。

### 2.5 EXE 重编译 —— ✅ `build/bin/TokenMonitor.exe`(2026-12-28 10:19)与 `frontend/dist`(10:06)、`frontend/src`(最新 10:02)时间戳同步,内嵌前端无过期。

### 2.6 移动端每页四图 —— ✅ `shots/layout-mobile/`
390×844 × 4 页 × 浅/深 × 首屏/中部/底部/全页 = 32 张;确认底部导航真实固定(`position:fixed` + `100dvh` + safe-area)。

### 2.7 终审截图 —— ✅ `shots/phase1.5/`
4 页 × 390×844 / 768×1024 / 1440×900(浅色)+ 390×844 与 1440×900 深色概览 = 14 张(整页)。

---

## 3. 硬约束合规(SPEC 开篇硬约束)

- 不重建项目 / 不删功能 / 不换技术栈(Vue3 + TS + ECharts + Pinia / Go + Wails)✓
- 不接真实 Basalt(`demo_mode = true`,mock 数据源)✓
- 不新增一级菜单(仍为 概览 / 用量 / 系统 / 设置)✓
- 不改无关后端架构 ✓
- **不以掩盖手段修溢出**:全源码 grep 无 `overflow-x:hidden`、无 `width:100vw`;`overflow:hidden` 仅用于组件圆角 / 进度条填充 / toast 等正当用途;且矩阵以实测 `scrollWidth`/裁切为准(640/640),不存在掩盖式修复。✓

---

## 4. 验收期间的测试框架修复(非应用代码)

仅调整验收工具 `frontend/scripts/layout-test/layout.mjs` 两处,**未改动任何应用代码**:

1. **SSE 帧模板捕获**:改用 Node `fetch` + `ReadableStream.getReader()` 读首个数据块(含完整 `hello`+`snapshot`)后即 `cancel`。旧实现 `page.goto`+`body()` 会因 SSE 流不结束而等到 load 超时、永远拿不到模板,导致引擎离线场景整体被跳过。
2. **`PAGE_READY['/usage']` 改为 `canvas, .empty-state`**:用量页趋势图为条件渲染(`UsageTrendChart.vue` `v-if="!isEmpty"`,空数据 → `EmptyState.empty-state`)。无请求场景下 canvas 仅在 loading 瞬间存在、随后被 `.empty-state` 取代,只等 canvas 会与"加载 → 空态"切换竞态而偶发超时(run 1/2 的 1 例 flaky 即此)。改为等任一即就绪,确定性;不影响其它场景(默认/长数字等 canvas 恒在、`.empty-state` 不出现)。

修复后矩阵由 run1 的 543/544(1 例竞态 flaky)变为 **640/640 全绿**。

---

## 5. 备注

- 布局矩阵使用 Playwright 自带 Chromium(headless),与系统 Chrome 同为 Blink 引擎,实测结果等价;如需以系统 Chrome channel 复核,将 `chromium.launch({ headless: true })` 改为 `chromium.launch({ headless: true, channel: 'chrome' })` 即可。
- 桌面窗口(Wails shell)与浏览器加载同一份内嵌前端;UI / 交互 / 主题 / SSE 均已通过 HTTP + 浏览器验收覆盖,桌面窗口本身仅为外壳。

---

## 6. 复现命令

```bash
# 布局矩阵(640 例)→ shots/layout-report.json
cd TokenMonitor/frontend
node scripts/layout-test/layout.mjs --base=http://127.0.0.1:9191

# 终审截图 → shots/phase1.5/
node scripts/layout-test/layout.mjs --base=http://127.0.0.1:9191 --final-shots

# 移动端四图 → shots/layout-mobile/
node scripts/layout-test/layout.mjs --base=http://127.0.0.1:9191 --mobile-shots

# 后端测试 / 类型检查 / 前端构建
cd TokenMonitor && go test ./...
cd TokenMonitor/frontend && npm run typecheck && npm run build
```