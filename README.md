# TokenMonitor

面向 Basalt / Lapilli 推理引擎的轻量 Windows 桌面监控：实时吞吐量、Token 用量统计（SSE 实时推送 + SQLite 持久化）、硬件监控、局域网浏览器访问。单 EXE 交付，前端嵌入二进制。

[![CI](https://github.com/mixiaobu/TokenMonitor/actions/workflows/ci.yml/badge.svg)](https://github.com/mixiaobu/TokenMonitor/actions/workflows/ci.yml)
[![Release](https://github.com/mixiaobu/TokenMonitor/actions/workflows/release.yml/badge.svg)](https://github.com/mixiaobu/TokenMonitor/actions/workflows/release.yml)

## 功能特性

- **实时监控**：引擎生成/输入速度、KV 缓存、并发与槽位状态，秒级刷新（SSE 实时推送）。
- **用量统计**：按日/小时的 Token 汇总、缓存命中率、请求明细，历史可跨天查询（SQLite 持久化）。
- **硬件监控**：NVIDIA GPU（利用率/显存/温度/功耗，NVML）+ CPU/内存。
- **局域网访问**：内置 HTTP 服务，局域网内任意设备用浏览器查看。
- **单文件部署**：前后端编译为单个 EXE，无运行时依赖，双击即用。

## 截图

| 概览 | 用量统计 |
| --- | --- |
| ![概览](docs/img/overview.png) | ![用量统计](docs/img/usage.png) |

| 硬件监控 | 移动端 |
| --- | --- |
| ![硬件监控](docs/img/system.png) | ![移动端](docs/img/mobile.png) |

## 支持引擎

- **Basalt / Lapilli**（llama.cpp 系 fork；Basalt 为 V100 移植的 C++ 推理内核，Lapilli 为其服务层名）。TokenMonitor 对接引擎暴露的监控端点：`GET /health`、`/metrics`、`/slots`、`/props`，默认 `http://127.0.0.1:9091`，支持引擎 `--api-key` 鉴权。
- 纯旁听设计：只发起 GET 轮询，不修改、不启停引擎；引擎版本从引擎自报（`/props` 的 `basalt.version`）透传显示，不做猜测。
- **暂未支持**：未实现上述 JSON 契约的其他引擎（包括原生上游 llama.cpp server，其 `/metrics` 形状不同）。

## Windows 运行环境要求

- Windows x64。
- WebView2 Runtime（Windows 11 自带 / 随 Edge 安装；缺失时应用启动会提示安装）。
- GPU 监控需 NVIDIA 显卡与官方驱动（NVML，无需 CUDA Toolkit）；无 NVIDIA 卡时自动隐藏 GPU 区块，其余功能不受影响。
- 无其他运行时依赖：SQLite 为纯 Go 实现，前端已嵌入二进制。

## 下载单文件 EXE

到 [Releases 页面](https://github.com/mixiaobu/TokenMonitor/releases/latest) 下载 `TokenMonitor.exe`，双击即可运行，无需安装。

## 使用方法

- 双击 `TokenMonitor.exe`：打开桌面窗口，同时启动内置 HTTP 服务。
- 默认监听 `0.0.0.0:9191`；端口可在设置中修改（热生效，仅读取配置文件 `network.port`，无 `--port` 命令行参数）。
- 单实例运行；端口被占用时会提示并退出。
- 关闭即真退出：无系统托盘、无开机自启。
- 设置页可切换到「演示」数据（mock 引擎），离线体验全部功能。

## 局域网访问

- 默认开启：启动后局域网内任意设备用浏览器访问 `http://<本机IP>:9191` 即可查看。
- 首次运行若系统防火墙询问，请允许「专用网络」。
- 设置页会显示当前局域网地址（IPv4 推荐地址 + IPv6 可折叠明细）并可一键复制。
- 局域网客户端为只读：仅可切换主题，其余写操作返回 403。

## 数据目录

默认 `%APPDATA%\TokenMonitor\`（回退 `~\.tokenmonitor`），包含：

- `config.json` —— 应用配置；
- `monitor.db` —— 统计数据库（SQLite，唯一持久账本）；
- `mock.db` —— 演示模式数据；
- `window-state.json` —— 窗口位置与大小；
- `backups/` —— 数据库备份快照（schema 迁移前自动留存）。

备份或迁移：复制整个目录即可。

## 从源码构建

前置要求：Go 1.27.5+、Node 24+、pnpm 11+、Wails CLI v2.17.4+。

```powershell
# 1. 构建前端（产出 frontend/dist —— go:embed 必需）
cd frontend
pnpm install --frozen-lockfile
pnpm run build
cd ..

# 2. 构建主程序
go build -o TokenMonitor.exe .
```

也可以直接使用 Wails CLI（自动执行上面的前端步骤，并注入 Windows 版本资源）：

```powershell
wails build   # 产物：build\bin\TokenMonitor.exe
```

正式 release 构建（含测试 / vet / 版本资源校验 / SHA256）：

```powershell
powershell -ExecutionPolicy Bypass -File build-release.ps1
# 产物：release\TokenMonitor.exe + SHA256SUMS.txt
```

为什么要先构建前端：`main.go` 通过 `//go:embed all:frontend/dist` 把前端嵌入二进制，`go build` 前 `frontend/dist` 必须存在。

## 自动化构建

- push 到 `main`：CI 运行测试并产出构建制品。
- 打 tag `v*.*.*`：触发 Release 工作流，构建单文件 EXE 并发布 Release（名称 `TokenMonitor v<版本>`，说明文字取自 `CHANGELOG.md` 对应版本小节）。

## 发布新版本

```powershell
.\scripts\set-version.ps1 -Version 1.1.0   # 同步全部版本源（config.go / wails.json / package.json / 测试断言）
# 在 CHANGELOG.md 手工补写 "## [1.1.0] - yyyy-MM-dd" 小节
.\scripts\publish.ps1 -Version 1.1.0       # 一键发布
```

`publish.ps1` 共 12 步：校验仓库 / 分支（main）/ 工作区干净 / origin 配置 / 远程无同名 tag → 调用 set-version 并补 CHANGELOG 骨架 → gofmt / go vet / go test / 前端 typecheck → 提交版本文件 → push main → 创建并 push tag `v1.1.0`（触发 Release 工作流）→ 输出 Actions 跟踪链接。

## 统计限制

使用统计数字前请了解（详见 [docs/PHASE3-ACCEPTANCE.md](docs/PHASE3-ACCEPTANCE.md) §12）：

1. **引擎重启清零**：未启用引擎 `--totals-file` 时，引擎累计计数器随引擎重启归零；TokenMonitor 在首次观测时重基线、不重复累计，并把缺口记为 `engine_restart`。`monitor.db` 是唯一持久账本。
2. **引擎前失败盲区**：未到达引擎的请求（4xx、解析错误等）监控不可见。
3. **环形缓冲窗口**：请求明细为 100 条环形缓冲，旧条目被覆盖；完整历史依赖按日/小时汇总。
4. **跨天归因**：请求按开始时间（`started_at`）归日，跨午夜请求的归日误差在单个请求时长内。
5. **采样粒度**：引擎/槽位轮询默认 1 秒、硬件 2 秒（可在设置调整）；平均生成速度仅在有有效解码时段时才有值。

## 已知问题

详见 [docs/PHASE7-ACCEPTANCE.md](docs/PHASE7-ACCEPTANCE.md) §9：

- V100（TCC 模式）SM 时钟偶发瞬时 0：驱动层读数透传，非应用 bug。
- 用量统计页偶发约 95 秒卡顿（观测到一次、未复现，观察项）。
- EXE 未代码签名：首次运行 SmartScreen 可能提示。
- `--totals-file` 未默认启用（见「统计限制」第 1 条）。

## 文档索引

- [docs/architecture.md](docs/architecture.md) —— 总体架构
- [docs/api-contract.md](docs/api-contract.md) —— 前后端 API 契约
- [docs/basalt-adapter.md](docs/basalt-adapter.md) —— 引擎适配层契约
- [docs/design-system.md](docs/design-system.md) —— 设计系统
- [docs/PHASE7-ACCEPTANCE.md](docs/PHASE7-ACCEPTANCE.md) —— Phase 7 验收报告（已知限制、构建指标）