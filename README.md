# TokenMonitor

面向 Basalt / Lapilli 推理引擎的轻量 Windows 桌面监控：实时吞吐量、Token 用量统计、硬件监控、局域网浏览器访问。单 EXE 交付，免安装。

[![CI](https://github.com/mixiaobu/TokenMonitor/actions/workflows/ci.yml/badge.svg)](https://github.com/mixiaobu/TokenMonitor/actions/workflows/ci.yml)
[![Release](https://github.com/mixiaobu/TokenMonitor/actions/workflows/release.yml/badge.svg)](https://github.com/mixiaobu/TokenMonitor/actions/workflows/release.yml)

**下载**：[Releases 页面](https://github.com/mixiaobu/TokenMonitor/releases/latest) 获取 `TokenMonitor.exe`，双击即用。

## 功能

- **实时推理监控**：生成/输入速度、KV 缓存、并发与槽位状态，秒级刷新（SSE 实时推送）。
- **Token 用量统计**：按日/小时的 Token 汇总、缓存命中率、请求明细，历史可跨天查询（SQLite 持久化）；统计日跨午夜自动更新，无需切换页面或刷新。
- **GPU、CPU、内存监控**：NVIDIA GPU（利用率/显存/温度/功耗，NVML）+ CPU/内存；无 NVIDIA 卡时自动隐藏 GPU 区块。
- **局域网移动端访问**：内置 HTTP 服务，局域网内任意设备用浏览器查看；移动端适配。
- **系统托盘与后台运行**：关闭窗口默认收起到托盘，后台采集/统计/局域网服务不中断；托盘悬停显示模型、吞吐、并发与今日用量；支持启动时最小化到托盘；托盘右键可完全退出（无开机自启动）。

## 截图

| 概览 | 用量统计 |
| --- | --- |
| ![概览](docs/img/overview.png) | ![用量统计](docs/img/usage.png) |

## 使用

1. 下载 `TokenMonitor.exe` 双击运行（Windows x64；需 WebView2 Runtime，Windows 11 自带 / 随 Edge 安装）。
2. 在设置页配置推理引擎地址，默认 `http://127.0.0.1:9091`，支持引擎 `--api-key` 鉴权。应用纯旁听：只发起 GET 轮询，不修改、不启停引擎。
3. 打开监控页面：本机 `http://127.0.0.1:9191`；局域网设备 `http://<本机IP>:9191`（局域网访问默认开启，首次运行若防火墙询问请允许「专用网络」）。
4. 端口/监听地址可在设置页修改（全部设置热生效，无需重启）；局域网客户端为只读，仅可切换主题。
5. 外观支持浅色/深色/跟随系统主题，选择即时生效。
6. 设置页底部「数据管理」可按类型与时间范围清理请求记录或历史数据。
7. 单实例运行，端口被占用时提示并退出。关闭窗口默认收起到托盘（后台继续采集与局域网服务），右键托盘「退出」完全关闭；「桌面行为」设置可改为关闭即退出、或启动时最小化到托盘。窗口位置与大小自动记忆；无开机自启动。
8. 引擎未启动时应用显示引擎离线，硬件采集与历史查询不受影响。
9. 所有数据保存在本机（SQLite），无需账号、不上传云端。

## 构建

前置要求：Go 1.27.5+、Node 24+、pnpm 11+、Wails CLI v2.17.4+。

```powershell
wails build   # 产物：build\bin\TokenMonitor.exe（自动先构建前端并嵌入二进制）
```

也可手动分步构建（`main.go` 经 `go:embed` 嵌入 `frontend/dist`，须先构建前端）：

```powershell
cd frontend; pnpm install --frozen-lockfile; pnpm run build; cd ..
go build -tags production -o TokenMonitor.exe .
```

> 注意：必须带 `-tags production`（`wails build` 自动带上）。plain `go build` 会触发
> Wails 的 fallback 路径弹出一个模态消息框阻塞主线程——表现为「窗口出现后过一会儿
> 自行退出」（点掉消息框即退出）。`go run .` 同理。

发布：打 tag `v*.*.*` 触发 Release 工作流，自动构建单文件 EXE 并发布（版本历史见 [CHANGELOG.md](CHANGELOG.md)）。

## 说明

- 系统要求：Windows x64；WebView2 Runtime（缺失时启动会提示安装）；GPU 监控需 NVIDIA 显卡与官方驱动（NVML，无需 CUDA Toolkit），无 NVIDIA 卡时其余功能不受影响。
- 支持引擎：Basalt / Lapilli（llama.cpp 系 fork），对接 `GET /health`、`/metrics`、`/slots`、`/props` 端点，引擎版本从引擎自报透传。未实现该 JSON 契约的其他引擎（包括原生上游 llama.cpp server）暂未支持。
- 数据目录：`%APPDATA%\TokenMonitor\`（回退 `~\.tokenmonitor`），包含 `config.json`（应用配置）、`monitor.db`（统计数据库，唯一持久账本）、`window-state.json`（窗口状态）、`backups/`（schema 迁移前自动备份）；备份或迁移复制整个目录即可。
- 统计限制（详见 [docs/PHASE3-ACCEPTANCE.md](docs/PHASE3-ACCEPTANCE.md) §12）：
  1. 引擎未启用 `--totals-file` 时，累计计数器随引擎重启归零；TokenMonitor 首次观测重基线、不重复累计，`monitor.db` 为唯一持久账本。
  2. 未到达引擎的请求（4xx、解析错误等）监控不可见。
  3. 请求明细为 100 条环形缓冲，旧条目被覆盖；完整历史依赖按日/小时汇总。
  4. 跨午夜请求整体归开始日（误差上界 = 单请求时长，通常 ≤ 数分钟）。
- 已知问题：
  - EXE 未代码签名，首次运行 SmartScreen 可能提示「仍要运行」。
  - V100（TCC 模式）SM 时钟偶发瞬时 0，为驱动层读数透传，非应用问题。
- 更多资料：[架构](docs/architecture.md) · [API 契约](docs/api-contract.md) · [引擎适配层](docs/basalt-adapter.md) · [设计系统](docs/design-system.md) · [验收报告](docs/PHASE7-ACCEPTANCE.md)
