# AGENTS.md — TokenMonitor 工程约定

面向所有参与本仓库开发的人与自动化代理。本文件只记录长期工程约定；
任务进度、验收报告、阶段记录写在 `docs/` 对应文档中。

## 定位

轻量级 Windows 本地监控软件：单 EXE 交付（Go + Wails v2 + Vue3 + Pinia + ECharts，
SQLite 纯 Go 驱动）。能用简单、清晰的实现解决的问题，不引入复杂框架、额外依赖
和多层抽象；不为工作量增加代码数量，也不写难以阅读的压缩式代码。

## 代码质量

- 可读性、可维护性、稳定性优先，兼顾性能与扩展性。
- 发现已有实现不合理时从根因解决，不在旧逻辑上叠加补丁。
- 函数职责单一；优先提前返回，减少深层嵌套。
- 公共逻辑统一复用，禁止复制粘贴实现相同功能。
- 避免过度封装、过度抽象和不必要的设计模式；不为尚不存在的需求提前建架构。
- 消除不必要的循环依赖和跨模块耦合，保持清晰数据流与明确模块边界。

## 命名

- 准确、简洁、有明确业务含义的英文命名；同一业务概念全项目统一。
- 遵循 Go / TypeScript / Vue 各自主流命名规范。
- 布尔值优先使用 is / has / can / should 等语义前缀。
- 避免无意义缩写、拼音、中英混合命名；避免 data1 / temp2 / newData /
  handleSomething 类模糊名称；避免过长或重复表达上下文的命名。
- 文件名、组件名、函数名与实际职责一致。

## 前端分层

- 页面（views）负责布局与业务展示；公共组件负责可复用界面与交互；
  composables 负责可复用响应式逻辑；Pinia 负责共享业务状态；
  API 层负责请求通信；utils 负责纯工具函数。
- 大量业务逻辑不堆在 Vue 模板中；避免复杂模板表达式与多层三元运算。
- 禁止滥用 any、类型断言、非空断言。
- 避免不必要的 watch、深度监听和重复响应式状态。
- 统一管理事件订阅、定时器及资源释放。
- CSS 统一使用 `frontend/src/styles/tokens.css` 设计变量；统一颜色、字号、
  间距、圆角和组件状态；避免大量重复 CSS、零散内联样式、!important 滥用、
  深层选择器和无依据魔法数字；桌面端与移动端共用合理基础样式，
  不为局部问题污染全局样式。

## Go 后端

- 遵循 Go 官方惯用写法；包职责明确，接口简洁。
- 不滥用全局变量、单例和互斥锁。
- 明确 goroutine 的所有权和退出机制。
- 正确处理 context、error 及资源释放；禁止无理由忽略错误；
  错误信息包含必要上下文。
- 避免在锁内执行耗时操作；避免不必要的内存分配、深拷贝和重复计算。
- 数据库操作保证事务完整性和幂等性。
- 禁止多个模块各自维护相互冲突的统计结果（统计口径只有权威一处）。

## 注释

- 简洁、准确的中文业务注释；重点说明设计原因、业务约束和特殊情况。
- 导出的 Go 标识符遵循 Go 文档注释规范。
- 复杂算法、并发处理、统计口径、单位换算、数据恢复等关键逻辑保留必要注释；
  简单代码不逐行解释。
- 删除过期注释、重复注释、废弃代码块。
- 正式代码中不保留大量解释性文字、阶段编号、代理名称、任务编号、
  修复过程描述和临时开发记录；有长期价值的设计决策写入 `docs/` 技术文档。

## 唯一性与复用

新增代码前先检查项目是否已有合适实现。当前权威实现：

| 业务规则 | 权威位置 |
| --- | --- |
| Token 用量 / 上下文容量 / 内存显存 / 模型参数 / 吞吐 / 功率 / 频率 / 百分比 / 时长 / 完整整数 | `frontend/src/utils/format.ts` |
| 日期范围与日期字符串处理 | `frontend/src/utils/format.ts` + `frontend/src/views/usage/format.ts` |
| SSE 事件处理（全应用唯一连接） | `frontend/src/api/sse.ts` + `frontend/src/stores/engine.ts` |
| 数据刷新逻辑 | `frontend/src/stores/engine.ts` |
| 请求与错误处理 | `frontend/src/api/client.ts` |
| 数据库查询与统计（双通道：A 累计 / B 明细） | `internal/storage/` |
| 统计提交后的用量事件发布 | `internal/usageevent/` + `internal/server/sse.go` |
| 图表基础配置 | `frontend/src/styles/chart-defaults.ts` + `frontend/src/composables/useChartTheme.ts` |
| 加载 / 空数据 / 异常状态 | `frontend/src/components/ui/` |

## 清理

开发过程中同步清理：未使用的变量和函数、未使用的 import、废弃组件、
无效配置、重复工具函数、无用依赖、调试输出、临时测试代码、不可达代码、
已失效的兼容分支、正式运行路径中的演示逻辑。

清理前确认没有实际引用和兼容性需求；不得误删数据库迁移、必要测试、
历史兼容逻辑和用户数据（如 `mock.db`）。

## 提交前检查

```
gofmt -l .            # 必须为空
go vet ./...
go test ./...
go test -race ./...   # 需要 gcc（CI 由 workflow 提供）
cd frontend && pnpm run typecheck && pnpm run build && pnpm run test
git diff --check      # 无空白错误
```

staticcheck 在环境支持时执行。项目当前无 ESLint / Prettier 配置。

审查 git diff 确认不存在：无关文件修改、大面积无意义格式变化、临时调试代码、
敏感信息（令牌、私人路径）、意外提交的构建产物、不必要的依赖变化。

以实际修改涉及的模块为重点；允许顺手整理直接相关的历史代码，
避免无关的全项目重构造成回归风险。

## 环境与构建

- Windows + PowerShell 5.1（`powershell.exe`）；含中文的 `.ps1` 必须 UTF-8 BOM；
  不使用 `<<<` here-string。
- 前端：pnpm 11.18 + Node 24；Wails CLI v2.17.4；Go 版本以 `go.mod` 为准。
- `main.go` 通过 `//go:embed all:frontend/dist` 嵌入前端：任何 `go build / vet / test`
  之前 `frontend/dist` 必须存在（CI 与发布脚本已保证此前端先行）。
- 发布构建（release.yml）只跑轻量语法门（前端 typecheck/vitest/build + gofmt/vet/go build）；
  大规模测试（go test / -race / v102 长套件 / 热重载压力 / 组件 e2e）由 main 分支 CI 在
  合并前承担——发布构建不承担全量测试，避免单轮发布墙钟超过一小时。
- 版本唯一来源：`internal/config/config.go` 的 `Version` 常量，
  用 `scripts/set-version.ps1 -Version X.Y.Z` 同步全部版本源。
- 数据库测试一律 `t.TempDir()` 临时库，不触碰用户 `%APPDATA%\TokenMonitor\`。