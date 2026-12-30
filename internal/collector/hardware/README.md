# internal/collector/hardware — 第二阶段:真实硬件采集

本目录为第二阶段(真实 GPU/CPU/内存采集)预留。第一阶段硬件数据全部来自
`internal/collector/mock` 的模拟实现(GPU0 "NVIDIA V100" 32GB、GPU1
"NVIDIA T400" 4GB、CPU、256GB RAM 等,含字段可空演示),不读取真实硬件。

接入方式(背景见仓库根 `docs/basalt-adapter.md`、`docs/architecture.md`):

1. 真实采集随 Basalt 适配器一并接入:GPU 指标优先走 Basalt/引擎侧接口或
   NVML 类库;CPU/内存可用纯 Go 的 `gopsutil` 等库(引入新依赖前先与负责人
   确认,保持单二进制、无 CGO 的构建约束)。
2. 输出沿用 `model.SystemStatus`(契约 §0:gpu[]/cpu/mem,字段可空规则——
   如 T400 的 `fan_percent`/`power_w` 恒为 null,采集不可用的字段置 null,
   前端显示"不可用")。
3. 数据进入现有 `collector.Event`("system" 事件,每 `collection.
   hardware_interval_ms` 一条)与 `SystemHistory` 环形缓冲(60 点),
   `/api/v1/system` 与 `/api/v1/system/history` 端点无需改动。
4. 硬件指标不写入 SQLite(仅内存缓冲 + SSE/REST 实时读取),保留期清理只
   作用于 request_log 与 daily_usage。