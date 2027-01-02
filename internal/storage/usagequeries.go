// usagequeries.go — 公开统计面的小查询（v1.0.6 契约 §3 status 拆分）。
// 与 sqlite.go/phase3.go 的既有查询同包同库；本文件只放 B 所有权的小计数/
// 汇总查询，不与存储核心（池/pragma/tx/清理/迁移）交叉。
package storage

// CountUsageGaps 返回 usage_gaps 总行数（/usage/status counts.gaps_recorded）。
// 小表 COUNT（缺口只在重启/重置/跨天无归属等事件产生），无索引需求。
func (d *DB) CountUsageGaps() (int64, error) {
	var n int64
	if err := d.rd.QueryRow(`SELECT COUNT(*) FROM usage_gaps`).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}
