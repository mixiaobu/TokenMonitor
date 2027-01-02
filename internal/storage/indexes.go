// indexes.go — 索引 DDL 注册表（v1.0.6 契约 §1/§2：B 的 EXPLAIN QUERY PLAN
// 提案由 A 落 DDL）。
//
// 机制：CREATE INDEX IF NOT EXISTS 幂等——每次 Open 全量应用注册表，旧用户库
// 下次启动自动补齐（与 schema 常量内索引同一 healing 语义，phase3.5 先例）。
// B 的提案到位后在 indexDDL 追加条目；每条注释必须附查询/收益/空间/写成本
// 四项（契约 §2），禁止未使用索引堆砌。
//
// 版本位预留：纯索引新增不改行语义，schemaVersionCurrent 维持 3 不上升
// （API 层 status 契约钉住 version=3）；若后续提案涉及结构变更（新表/新列），
// 届时升版本号并在 migrate 增加对应步骤（事务安全 + 失败回滚框架已就位）。
package storage

import (
	"database/sql"
	"fmt"
)

// indexDDL 是 v1.0.6 索引注册表（B 的 EXPLAIN 审计提案，A 裁定落 DDL）。
// 每条注释附契约 §2 四项：查询 / 收益 / 空间 / 写成本。
var indexDDL = []string{
	// idx_request_log_model_started —— 服务 GET /usage/requests?model=X 的
	// COUNT 与分页（model 等值 + started_at 范围/排序）。
	//   查询：request_log 按模型过滤的明细页（COUNT + 分页 SELECT）。
	//   收益：B 实测 1M 库 COUNT 1200ms → 21ms（57x）；分页同走该索引。
	//   空间：~25-30MB / 1M 行（三索引合计 216→272MB 的主要增量）。
	//   写成本：1M 一次性构建 4.2s；此后每次 INSERT 多维护一个索引——
	//     监控应用写入速率（请求完成驱动）下可忽略。
	//   裁定：模型过滤是明细页真实功能，收益/成本比成立 → 落地。
	`CREATE INDEX IF NOT EXISTS idx_request_log_model_started ON request_log(model, started_at)`,
}

// 审计未落地项（B 实测，A 认可，留档防重复提案）：
//   - idx_request_log_started_total(started_at, total_tokens)：排序查询
//     1109ms → 1321ms 无收益（范围+排序组合消不掉文件排序），纯写成本 → 拒。
//   - idx_usage_gaps_recorded：RecentGaps 基线已 0.5ms（表行数极少）→ 拒。
//   - idx_request_log_status（schema 常量内既有）：EXPLAIN 未见使用（status
//     低基数，planner 恒选 started_at 索引）→ 保留：DROP 需迁移且收益仅是
//     可忽略的写成本，风险大于收益。

// applyIndexDDL 在写连接上幂等应用索引注册表（Open 阶段调用；建索引需要写锁）。
func applyIndexDDL(db *sql.DB) error {
	for _, ddl := range indexDDL {
		if _, err := db.Exec(ddl); err != nil {
			return fmt.Errorf("索引 DDL: %w", err)
		}
	}
	return nil
}
