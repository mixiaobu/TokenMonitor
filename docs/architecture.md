# TokenMonitor 架构文档(第一阶段)

> 产品:本地大模型推理监控软件。桌面窗口(Wails)+ 局域网浏览器访问,同一后端实例。
> 第一阶段:**Mock Collector** 驱动全部页面;真实 Basalt/硬件采集为第二阶段(接口调研见 `docs/basalt-adapter.md`)。

## 1. 技术栈(硬性约束)

- 后端:Go 1.27 + Wails v2(v2.17.4)+ `net/http` + SQLite(`modernc.org/sqlite` 纯 Go 驱动)+ SSE + `embed` 内嵌前端。
- 前端:Vue 3 + TypeScript(严格模式)+ Vite + Vue Router + Pinia + ECharts(按需引入)+ `lucide-vue-next` + 原生 CSS/CSS Variables。
- 禁止:Electron、Python 后端、外部数据库、在线 CDN/字体、大型 UI 框架、微服务。
- 业务数据一律走 HTTP API + SSE;页面不依赖 Wails 专用 JS API(桌面与网页行为一致)。

## 2. 进程模型

```
TokenMonitor.exe(单进程)
├── Wails 窗口(WebView2)──加载──▶ 内置 HTTP 服务(127.0.0.1:9191)
├── net/http 服务(可配置监听地址,默认 0.0.0.0:9191)
│   ├── /            内嵌前端静态资源(embed frontend/dist)
│   ├── /api/v1/*    REST API
│   └── /api/v1/events  SSE 事件流
├── Collector 调度器(唯一采集循环,与客户端数量无关)
│   └── MockCollector(第一阶段;接口已为 Basalt/Hardware 采集器预留)
├── SSE Hub(多客户端广播,共享同一采集结果)
└── SQLite(演示库与正式库严格分离)
```

- **单一数据源**:所有 HTTP 客户端与桌面窗口读取同一 `CollectorHub` 状态;采集循环每 `engine_interval`(默认 1s)/`hardware_interval`(默认 2s)运行一次,与连接数无关。
- **桌面窗口加载 `http://127.0.0.1:<port>/`**:Wails assetserver 通过反向代理(`httputil.ReverseProxy`)把窗口请求转发到内置 HTTP 服务,保证桌面与浏览器走完全相同的代码路径(SSE 可透传)。若端口被占用,启动时输出明确错误并退出(错误提示见 §7)。
- 关闭程序:优雅停机,释放 9191 端口、停止采集循环、关闭 SQLite。

## 3. 目录结构与文件职责

```
TokenMonitor/
├── main.go                      # [A] 入口:启动 HTTP 服务 + Wails 窗口;embed frontend/dist
├── go.mod / go.sum              # [A]
├── wails.json                   # [A]
├── build/                       # [A] Wails 资源(图标、manifest)
├── internal/
│   ├── app/app.go               # [A] Wails App 结构、生命周期(启动/关闭钩子)
│   ├── config/config.go         # [A] 设置读写:%APPDATA%\TokenMonitor\config.json(校验、默认值)
│   ├── server/server.go         # [A] net/http 服务:路由、静态嵌入、优雅停机、端口占用检测
│   ├── server/sse.go            # [A] SSE Hub:订阅/广播/重连快照
│   ├── server/proxy.go          # [A] Wails assetserver → 内置服务反向代理
│   ├── api/handlers.go          # [A] /api/v1/* 路由与处理器(读 CollectorHub、写 Config)
│   ├── api/dto.go               # [A] 请求/响应 DTO(与 docs/api-contract.md 一一对应)
│   ├── model/types.go           # [A] 领域类型(Usage/Request/Hardware/Settings 等)
│   ├── collector/collector.go   # [A] Collector 接口 + CollectorHub(调度、状态缓存、事件发布)
│   ├── collector/mock/mock.go   # [A] 模拟采集器(30 天一致历史 + 实时状态机 + 演示标记)
│   ├── collector/basalt/        # [第二阶段] Basalt 采集器(第一阶段仅占位 README)
│   ├── collector/hardware/      # [第二阶段] 硬件采集器(NVML 等,第一阶段仅占位 README)
│   ├── storage/sqlite.go        # [A] SQLite:建表、daily_usage/request_log 读写、保留策略
│   └── stream/broker.go         # [A] 事件总线(与 server/sse.go 协作;也可合并)
├── frontend/                    # [B/C/D/E] Vue 应用(见 §4)
│   ├── package.json / vite.config.ts / tsconfig.json / index.html
│   └── src/
│       ├── main.ts              # [B] 应用引导(Pinia/Router/主题初始化)
│       ├── App.vue              # [B] 应用外壳:顶栏(桌面)+ 底部导航(移动)+ <router-view>
│       ├── router/index.ts      # [B] 四路由:概览/用量/系统/设置
│       ├── stores/              # [B] engine.ts(引擎状态+实时流)、settings.ts、theme.ts
│       ├── api/client.ts        # [B] 类型化 fetch 封装 + SSE 客户端(重连/隐藏降频)
│       ├── components/          # [B] 公共组件(见 §4)
│       ├── styles/              # [B] tokens.css(设计变量)、base.css、themes.css
│       └── views/
│           ├── OverviewView.vue # [C]
│           ├── UsageView.vue    # [D]
│           ├── SystemView.vue   # [E]
│           └── SettingsView.vue # [E]
├── docs/                        # 本文档、basalt-adapter.md、api-contract.md、design-system.md
├── tests/                       # [A] Go 集成测试入口说明(单测随包放置)
└── README.md                    # 启动/构建/访问说明
```

**文件所有权**(并发红线):每个文件只有一个负责代理;跨文件需求通过 `docs/api-contract.md` 与 `docs/design-system.md` 沟通,由主代理集成。

- A:main.go、internal/**、go.mod、wails.json、build/**
- B:frontend 脚手架、App.vue、router、stores、api/client.ts、components/**、styles/**
- C:frontend/src/views/OverviewView.vue 及其私有组件(views/overview/**)
- D:frontend/src/views/UsageView.vue 及其私有组件(views/usage/**)
- E:frontend/src/views/SystemView.vue、SettingsView.vue 及私有组件(views/system/**、views/settings/**)

## 4. 前端公共组件(B 提供,C/D/E 只读使用)

`components/`:
- `PageHeader.vue` — 页面标题区(页名 + 右侧操作槽)
- `Section.vue` — 内容分区(模块标题 + 细顶线,非卡片)
- `StatLine.vue` — 关键数字行(label + tabular-nums 大数字 + 单位 + 可选趋势)
- `Divider.vue` / `KVTable.vue` — 细分割线、键值对齐表
- `StatusDot.vue` — 状态点(在线/离线/警告,小面积状态色)
- `TrendChart.vue` — ECharts 封装(折线/堆叠柱;按需引入;增量更新;resize;销毁)
- `DataTable.vue` — 紧凑表格(排序/分页/空态;移动端转列表由页面处理)
- `ProgressBar.vue` — 细进度条(利用率/显存)
- `Badge.vue` — 小徽章(演示数据/状态;克制)
- `FormField.vue` — 表单行(label + 控件 + 校验信息)
- `ToastHost.vue` — 全局提示(设置保存反馈等)

图表规范:ECharts 按需(`echarts/core` + LineChart/BarChart + Grid/Tooltip/Toolbox 按需),禁止全量 `import * as echarts`。颜色只用语义令牌(见 design-system)。

## 5. 数据流

1. MockCollector 状态机每秒推进一步(请求生命周期:空闲→等待→预填充→生成→完成;偶发双并发、引擎离线/重连演示、部分硬件字段 null)。
2. CollectorHub 缓存最新快照;变化时向 SSE Hub 发布事件(`snapshot`/`engine`/`requests`/`system`/`usage`)。
3. 浏览器/桌面经 `/api/v1/events` 订阅;断线自动重连(EventSource 原生 + 前端退避),重连后服务端先推完整 `snapshot`(客户端**不**重置历史累计)。
4. REST 拉取型接口(用量聚合、历史明细)直接查 SQLite/内存聚合,与 SSE 推送型接口(实时状态)分离。
5. 页面隐藏(`document.hidden`)时客户端暂停图表重绘,恢复可见时立即刷新;服务端推送不停(多客户端共享一份采集)。

## 6. 存储

- 配置:`%APPDATA%\TokenMonitor\config.json`(JSON,含校验;API Key 存储于此,**任何 GET 接口不回传明文**,返回掩码 `sk-***last4`)。
- 数据库(纯 Go SQLite,文件 `%APPDATA%\TokenMonitor\`):
  - `mock.db` — 演示数据(第一阶段全部页面数据来自此;与正式库**严格分离**,模拟 Token 永不写入正式库)
  - `monitor.db` — 正式历史(第二阶段启用;第一阶段建表但不写入)
- 表:`daily_usage(date PK, input_tokens, output_tokens, cached_tokens, total_tokens, requests, avg_decode_tok_s)`、`request_log(id PK, engine_instance_id, model, started_at, ended_at, status, input_tokens, output_tokens, cached_tokens, prefill_tokens, total_tokens, duration_ms, decode_tok_s, finish_reason)`。
- 保留策略:请求记录默认保留 30 天、每日统计默认保留 366 天(设置为可调,启动时清理)。

## 7. 生命周期与错误处理

- **端口占用**:9191(或配置端口)被占 → 启动时检测(`net.Listen` 失败)→ 弹窗/控制台明确提示「端口 9191 已被占用,可在设置中更换」→ 退出码非 0。**HTTP 服务先于 Wails 窗口启动**;失败则不开窗口。
- **引擎离线(演示)**:MockCollector 周期性演示离线→重连;概览显示离线态,历史累计保留,曲线显示缺口(不伪造为零)。
- **数据不可用**:字段用 `null` 表达,前端显示「—」(横线);禁止把 null 画成 0。
- **SSE 断线**:客户端指数退避重连(1s→2s→4s→…→30s 上限);重连成功推 snapshot 对齐状态。
- **退出**:Wails 关闭事件 → 停采集 → 停 SSE → 关 DB → 关 listener → 进程退出(端口释放)。

## 8. 构建与运行

```powershell
# 开发(前端热更新 + 桌面窗口)
wails dev

# 前端单独构建(产出 frontend/dist,供 embed)
cd frontend; npm install; npm run build   # 含 vue-tsc 类型检查

# 生产 EXE(先构建前端,wails build 也会按 wails.json 自动执行)
wails build        # 产出 build\bin\TokenMonitor.exe

# 质量门禁
go fmt ./... ; go vet ./... ; go test ./...
cd frontend; npx vue-tsc --noEmit ; npm run build
```

- Go 工具链:`C:\Users\mixiaobu\sdk\go1275\go\bin`(本机标准库完整副本);GOPROXY=https://goproxy.cn,direct;GOFLAGS=-buildvcs=false。
- Wails CLI:`%USERPROFILE%\go\bin\wails.exe`(v2.17.4)。
- 运行:`TokenMonitor.exe` 双击 → 自动开桌面窗口 + 监听 9191;局域网手机访问 `http://<本机IP>:9191`。

## 9. 第一阶段边界(明确不做)

真实 Basalt 采集、真实硬件采集(NVML)、登录/权限体系、模型管理、服务管理、自启动、保活、电费/能耗、告警、AI 助手。设置页「测试连接」在演示模式下必须明确提示「真实采集未接入」,不得模拟成功。