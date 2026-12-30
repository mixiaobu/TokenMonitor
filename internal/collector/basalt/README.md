# internal/collector/basalt — 第二阶段:真实 Basalt 采集器

本目录为第二阶段(真实 Basalt 引擎采集)预留。第一阶段不实现任何真实采集:
全部数据来自 `internal/collector/mock`(Mock 采集器),`internal/app` 装配的
也是 Mock 源。

接入方式(详见仓库根 `docs/basalt-adapter.md` 与 `docs/architecture.md`):

1. 在本包实现 `internal/collector.Collector` 接口(`Name/Start/Stop/Tick/
   Snapshot/EngineStatus/RequestList/SystemStatus/LiveState/Today/
   ThroughputWindow/SystemHistory/SetIntervals`),数据来源为 Basalt 引擎的
   REST API(默认 `http://127.0.0.1:9091`,以设置页 `engine.base_url` 为准)。
2. 采集事件沿用现有 `collector.Event` 类型(`engine/requests/throughput/
   system`),由 `CollectorHub` 推给 SSE hub 与快照缓存,上层
   (`internal/api`、`internal/server`)无需改动。
3. 真实历史写入 `monitor.db`(与 `mock.db` 严格分离,见
   `docs/architecture.md` §5);`internal/storage` 已建好 schema,第二阶段
   直接复用 CRUD 与聚合查询。
4. 设置页 `engine.type` 切换采集源、`demo_mode` 控制演示标记(契约 §0),
   本包应在 `app` 装配处按配置选择 Mock 或 Basalt 源。

注意:开发机上 9091 端口可能运行着真实 Basalt 引擎,联调前先与负责人确认,
避免干扰真实实例。